package cache

import (
	"context"
	"testing"

	"github.com/nohles/go-toolkit/pkg/fetcher"
	"github.com/nohles/go-toolkit/pkg/manifest"
	"github.com/nohles/go-toolkit/pkg/parser/epub"
	"github.com/nohles/go-toolkit/pkg/pub"
	"github.com/readium/cli/pkg/serve/session"
	"github.com/stretchr/testify/require"
)

func TestEPUBPositionsRetention(t *testing.T) {
	cp := &CachedPublication{}
	ctx := t.Context()
	load := func(ctx context.Context, data []byte) *fetcher.ResourceError {
		r, err := cp.positionsResource(ctx, fetcher.NewBytesResource(pub.PositionsLink, func() []byte { return data }), true)
		defer r.Close()
		if err == nil {
			got, e := r.Read(ctx, 0, 0)
			require.Nil(t, e)
			require.Equal(t, data, got)
		}
		return err
	}
	require.NotNil(t, load(ctx, nil))
	require.Nil(t, cp.positionsJSON)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.Nil(t, load(canceled, []byte("canceled")))
	require.Nil(t, cp.positionsJSON)
	require.Nil(t, load(ctx, make([]byte, maxPositionsBytes+1)))
	require.Nil(t, cp.positionsJSON)
	require.Nil(t, load(ctx, make([]byte, maxPositionsBytes, maxPositionsBytes*2)))
	require.Equal(t, maxPositionsBytes, cap(cp.positionsJSON))
	hit, e := cp.positionsResource(ctx, fetcher.NewBytesResource(pub.PositionsLink, func() []byte { t.Fatal("regenerated"); return nil }), true)
	require.Nil(t, e)
	defer hit.Close()
	cp.RefreshSession(nil)
	require.Nil(t, cp.positionsJSON)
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
			r, e := cp.AssetResourceLocked(t.Context(), link, variant != "query")
			cp.Mu.RUnlock()
			require.Nil(t, e)
			defer r.Close()
			_, e = r.Length(t.Context())
			require.Nil(t, e)
			require.Equal(t, variant == "local", cp.positionsJSON != nil)
		})
	}
}
