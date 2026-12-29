package serve

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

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
	var text strings.Builder
	for i := range 5000 {
		text.WriteString(strconv.Itoa(i))
	}
	require.NoError(t, os.WriteFile(file+".new", buildMiniEPUB(t, text.String(), "two"), 0600))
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
