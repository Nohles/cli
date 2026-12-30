package serve

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nohles/go-toolkit/pkg/fetcher"
	"github.com/nohles/go-toolkit/pkg/manifest"
	"github.com/nohles/go-toolkit/pkg/parser/epub"
	"github.com/nohles/go-toolkit/pkg/pub"
	"github.com/stretchr/testify/require"
)

func TestEPUBPositionsHTTP(t *testing.T) {
	router, base := compressionRouter(t)
	path := base + "/~readium/positions.json"
	request := func(method, query, rng, encoding string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path+query, nil)
		req.Header.Set("Range", rng)
		req.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	first := request("GET", "", "", "identity")
	require.Equal(t, 200, first.Code)
	body := first.Body.Bytes()
	require.Contains(t, string(body), `"positions"`)
	head := request("HEAD", "", "", "identity")
	require.Equal(t, 200, head.Code)
	require.Empty(t, head.Body.Bytes())
	require.Equal(t, strconv.Itoa(len(body)), head.Header().Get("Content-Length"))
	require.Equal(t, first.Header().Get("Content-Type"), head.Header().Get("Content-Type"))
	for _, method := range []string{"GET", "HEAD"} {
		w := request(method, "", "bytes=0-0", "gzip")
		require.Equal(t, 206, w.Code)
		require.Empty(t, w.Header().Get("Content-Encoding"))
		require.Equal(t, "bytes 0-0/"+strconv.Itoa(len(body)), w.Header().Get("Content-Range"))
		if method == "GET" {
			require.Equal(t, body[:1], w.Body.Bytes())
		} else {
			require.Empty(t, w.Body.Bytes())
		}
	}
	require.Equal(t, body[3:9], request("GET", "", "bytes=3-8", "identity").Body.Bytes())
	require.Equal(t, 416, request("GET", "", "bytes=999999-", "identity").Code)
	query := request("GET", "?x=1", "", "identity")
	require.Equal(t, 200, query.Code)
	require.Equal(t, body, query.Body.Bytes())
	compressed := request("GET", "", "", "gzip")
	require.Equal(t, "gzip", compressed.Header().Get("Content-Encoding"))
	reader, err := gzip.NewReader(compressed.Body)
	require.NoError(t, err)
	defer reader.Close()
	got, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, body, got)
	require.Equal(t, body, request("GET", "", "", "identity").Body.Bytes())
}

func longChapter() string {
	var text strings.Builder
	for i := range 5000 {
		text.WriteString(strconv.Itoa(i))
	}
	return text.String()
}

type disconnectedPositionsWriter struct {
	*httptest.ResponseRecorder
	onWrite func()
}

func (w disconnectedPositionsWriter) Write([]byte) (int, error) { w.onWrite(); return 0, syscall.EPIPE }

func TestEPUBPositionsConcurrentAndReplacement(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "book.epub")
	require.NoError(t, os.WriteFile(file, buildMiniEPUB(t, "one", "two"), 0600))
	s := NewServer(ServerConfig{}, Remote{LocalDirectory: dir})
	router := s.Routes()
	cp, err := s.getPublication(authContext("book.epub"))
	require.NoError(t, err)
	defer cp.Release()
	defer cp.OnEvict()
	path := "/webpub/" + fileToken("book.epub") + "/~readium/positions.json"
	get := func(w http.ResponseWriter) { router.ServeHTTP(w, httptest.NewRequest("GET", path, nil)) }
	var wg sync.WaitGroup
	var responses [12]*httptest.ResponseRecorder
	for i := range responses {
		responses[i] = httptest.NewRecorder()
		wg.Go(func() { get(responses[i]) })
	}
	wg.Wait()
	body := responses[0].Body.Bytes()
	for _, w := range responses {
		require.Equal(t, 200, w.Code)
		require.Equal(t, body, w.Body.Bytes())
	}
	// A stalled or disconnected client must not block another positions request.
	wrote := false
	get(disconnectedPositionsWriter{httptest.NewRecorder(), func() {
		wrote = true
		other := httptest.NewRecorder()
		get(other)
		require.Equal(t, body, other.Body.Bytes())
	}})
	require.True(t, wrote)
	again := httptest.NewRecorder()
	get(again)
	require.Equal(t, body, again.Body.Bytes())
	// Use enough distinct text to change the compressed chapter's position count.
	require.NoError(t, os.WriteFile(file+".new", buildMiniEPUB(t, longChapter(), "two"), 0600))
	require.NoError(t, os.Rename(file+".new", file))
	updated := httptest.NewRecorder()
	get(updated)
	require.Equal(t, 200, updated.Code)
	require.Greater(t, updated.Body.Len(), len(body))
	require.NoError(t, os.Remove(file))
	missing := httptest.NewRecorder()
	get(missing)
	require.Equal(t, 404, missing.Code)
}

// gatedFetcher stalls positions generation, which looks up every chapter with
// the bare reading order link, and records reads after Close.
type gatedFetcher struct {
	fetcher.Fetcher
	gate    atomic.Bool
	entered chan struct{}
	resume  chan struct{}
	closed  atomic.Bool
	misused atomic.Bool
}

func (f *gatedFetcher) Get(ctx context.Context, link manifest.Link) fetcher.Resource {
	if f.gate.CompareAndSwap(true, false) {
		close(f.entered)
		<-f.resume
	}
	if f.closed.Load() {
		f.misused.Store(true)
	}
	return f.Fetcher.Get(ctx, link)
}

func (f *gatedFetcher) Close() { f.closed.Store(true); f.Fetcher.Close() }

// While positions are generated and more positions requests queue behind them,
// the rest of the book must stay readable, a replaced file must be served from
// its own publication, and eviction must not close the one being read.
func TestEPUBPositionsGenerationDoesNotBlockBook(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "book.epub")
	require.NoError(t, os.WriteFile(file, buildMiniEPUB(t, "one", "two"), 0600))
	s := NewServer(ServerConfig{}, Remote{LocalDirectory: dir})
	router := s.Routes()
	cp, err := s.getPublication(authContext("book.epub"))
	require.NoError(t, err)
	gated := &gatedFetcher{Fetcher: cp.Publication.Fetcher, entered: make(chan struct{}), resume: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(gated.resume) })
	defer resume()
	b := pub.NewServicesBuilder(map[pub.ServiceName]pub.ServiceFactory{pub.PositionsService_Name: epub.PositionsServiceFactory(nil)})
	b.ExposeLinks(pub.PositionsService_Name)
	cp.Publication = pub.New(manifest.Manifest{
		Metadata:     cp.Publication.Manifest.Metadata,
		ReadingOrder: cp.Publication.Manifest.ReadingOrder,
	}, gated, b)
	chapter := cp.Publication.Manifest.ReadingOrder[0].Href.String()
	cp.Release()

	start := func(asset string) (*httptest.ResponseRecorder, chan struct{}) {
		w, done := httptest.NewRecorder(), make(chan struct{})
		go func() {
			defer close(done)
			router.ServeHTTP(w, httptest.NewRequest("GET", "/webpub/"+fileToken("book.epub")+"/"+asset, nil))
		}()
		return w, done
	}
	finish := func(w *httptest.ResponseRecorder, done chan struct{}) []byte {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "request waited for positions generation")
		}
		require.Equal(t, 200, w.Code)
		return w.Body.Bytes()
	}

	const positions = "~readium/positions.json"
	gated.gate.Store(true)
	first, firstDone := start(positions)
	<-gated.entered
	queued, queuedDone := start(positions)
	time.Sleep(20 * time.Millisecond) // let it reach the queue
	finish(start("manifest.json"))
	finish(start(chapter))

	require.NoError(t, os.WriteFile(file+".new", buildMiniEPUB(t, longChapter(), "two"), 0600))
	require.NoError(t, os.Rename(file+".new", file))
	replaced := finish(start(positions))
	require.NotContains(t, string(replaced), `"total":3}`)
	cp.OnEvict()
	require.False(t, gated.closed.Load())

	resume()
	old := finish(first, firstDone)
	require.Contains(t, string(old), `"total":3}`)
	require.Equal(t, old, finish(queued, queuedDone))
	require.Equal(t, replaced, finish(start(positions)))
	require.True(t, gated.closed.Load())
	require.False(t, gated.misused.Load())
}
