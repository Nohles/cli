package cache

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nohles/go-toolkit/pkg/fetcher"
	"github.com/nohles/go-toolkit/pkg/manifest"
	"github.com/nohles/go-toolkit/pkg/parser/epub"
	"github.com/nohles/go-toolkit/pkg/pub"
	"github.com/readium/cli/pkg/serve/session"
	"github.com/stretchr/testify/require"
)

func TestEPUBPositionsRetention(t *testing.T) {
	cp := EncapsulatePublication(nil, nil, false)
	ctx := t.Context()
	load := func(ctx context.Context, data []byte) *fetcher.ResourceError {
		r, err := cp.generatePositions(ctx, cp.positions, fetcher.NewBytesResource(pub.PositionsLink, func() []byte { return data }), true)
		defer r.Close()
		if err == nil {
			got, e := r.Read(ctx, 0, 0)
			require.Nil(t, e)
			require.Equal(t, data, got)
		}
		return err
	}
	require.NotNil(t, load(ctx, nil))
	require.Nil(t, cp.positions.data)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := cp.generatePositions(canceled, cp.positions, fetcher.NewBytesResource(pub.PositionsLink, func() []byte { t.Error("generated for a canceled request"); return nil }), true)
	require.NotNil(t, err)
	require.Nil(t, cp.positions.data)
	require.Nil(t, load(ctx, make([]byte, maxPositionsBytes+1)))
	require.Nil(t, cp.positions.data)
	require.True(t, cp.positions.oversized)
	cp.RefreshSession(nil)
	require.Nil(t, load(ctx, make([]byte, maxPositionsBytes, maxPositionsBytes*2)))
	require.Equal(t, maxPositionsBytes, cap(cp.positions.data))
	hit, e := cp.generatePositions(ctx, cp.positions, fetcher.NewBytesResource(pub.PositionsLink, func() []byte { t.Fatal("regenerated"); return nil }), true)
	require.Nil(t, e)
	defer hit.Close()
	cp.RefreshSession(nil)
	require.Nil(t, cp.positions.data)
	n, e := hit.Length(ctx)
	require.Nil(t, e)
	require.EqualValues(t, maxPositionsBytes, n)
}

func TestEPUBPositionsEligibility(t *testing.T) {
	for _, variant := range []string{"local", "remote", "session", "query", "other service", "shadowed link"} {
		t.Run(variant, func(t *testing.T) {
			factory := epub.PositionsServiceFactory(nil)
			if variant == "other service" {
				factory = pub.PerResourcePositionsServiceFactory(*pub.PositionsLink.MediaType)
			}
			b := pub.NewServicesBuilder(map[pub.ServiceName]pub.ServiceFactory{pub.PositionsService_Name: factory})
			b.ExposeLinks(pub.PositionsService_Name)
			cp := EncapsulatePublication(pub.New(manifest.Manifest{}, nil, b), nil, variant == "remote")
			if variant == "session" {
				cp.Session = &session.ReadingSessionDocument{}
			}
			link := pub.PositionsLink
			if variant == "shadowed link" {
				link.MediaType = nil
			}
			cp.Mu.RLock()
			r, generate := cp.AssetResourceLocked(t.Context(), link, variant != "query")
			cp.Mu.RUnlock()
			var e *fetcher.ResourceError
			if generate != nil {
				r, e = generate()
			}
			require.Nil(t, e)
			defer r.Close()
			_, e = r.Length(t.Context())
			require.Nil(t, e)
			require.Equal(t, variant == "local", cp.positions.data != nil)
		})
	}
}

// A refresh must neither wait for a running generation nor receive its result.
func TestEPUBPositionsRefreshDuringGeneration(t *testing.T) {
	cp := EncapsulatePublication(nil, nil, false)
	before := cp.positions
	started, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	resource := func(body string) *fetcher.BytesResource {
		return fetcher.NewBytesResource(pub.PositionsLink, func() []byte { return []byte(body) })
	}
	go func() {
		defer close(done)
		_, _ = cp.generatePositions(t.Context(), before, fetcher.NewBytesResource(pub.PositionsLink, func() []byte {
			close(started)
			<-resume
			return []byte("old")
		}), true)
	}()
	<-started
	refreshed := make(chan struct{})
	go func() { cp.RefreshSession(nil); close(refreshed) }()
	select {
	case <-refreshed:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "refresh waited for positions generation")
	}
	release()
	<-done
	// Also a request resolved before the refresh that only runs now.
	_, err := cp.generatePositions(t.Context(), before, resource("old"), true)
	require.Nil(t, err)
	require.Nil(t, cp.positions.data)
	r, err := cp.generatePositions(t.Context(), cp.positions, resource("new"), true)
	require.Nil(t, err)
	got, err := r.Read(t.Context(), 0, 0)
	require.Nil(t, err)
	require.Equal(t, "new", string(got))
}

// Once an oversized response has initialized the toolkit's lazy state, later
// requests are generated side by side instead of one at a time.
func TestEPUBPositionsOversizedDoNotQueue(t *testing.T) {
	cp := EncapsulatePublication(nil, nil, false)
	big := make([]byte, maxPositionsBytes+1)
	_, err := cp.generatePositions(t.Context(), cp.positions, fetcher.NewBytesResource(pub.PositionsLink, func() []byte { return big }), true)
	require.Nil(t, err)
	var both, wg sync.WaitGroup
	both.Add(2)
	for range 2 {
		wg.Go(func() {
			_, _ = cp.generatePositions(t.Context(), cp.positions, fetcher.NewBytesResource(pub.PositionsLink, func() []byte {
				both.Done()
				both.Wait()
				return big
			}), true)
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "oversized generations were serialized")
	}
}
