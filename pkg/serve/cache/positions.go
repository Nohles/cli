package cache

import (
	"context"

	"github.com/nohles/go-toolkit/pkg/fetcher"
	"github.com/nohles/go-toolkit/pkg/manifest"
	"github.com/nohles/go-toolkit/pkg/parser/epub"
	"github.com/nohles/go-toolkit/pkg/pub"
)

const maxPositionsBytes = 256 << 10

// positionsCache holds the generated JSON for one state of a publication. A
// session refresh replaces the whole value, so a generation that started before
// it can only fill the discarded one. Fields are guarded by positionsMu.
type positionsCache struct {
	data      []byte
	oversized bool
}

// AssetResourceLocked requires Mu for reading. Always resolve the resource
// normally, including on hits. Only the EPUB service's lazy JSON is reusable.
//
// A non-nil generate means the resource is generated positions: the caller must
// call it after releasing Mu and use its resource instead. The publication must
// stay retained until then.
func (cp *CachedPublication) AssetResourceLocked(ctx context.Context, link manifest.Link, canonical bool) (res fetcher.Resource, generate func() (fetcher.Resource, *fetcher.ResourceError)) {
	res = cp.Publication.Get(ctx, link)
	generated, ok := res.(*fetcher.BytesResource)
	if !ok || cp.Remote || cp.Session != nil || generated.Link().MediaType != pub.PositionsLink.MediaType ||
		generated.Link().Href.String() != pub.PositionsLink.Href.String() {
		return res, nil
	}
	service, ok := cp.FindService(pub.PositionsService_Name).(*epub.PositionsService)
	if !ok || len(service.Links()) == 0 {
		return res, nil
	}
	reusable := canonical && link.MediaType == pub.PositionsLink.MediaType &&
		link.Href.String() == pub.PositionsLink.Href.String()
	stored := cp.positions
	return res, func() (fetcher.Resource, *fetcher.ResourceError) {
		return cp.generatePositions(ctx, stored, generated, reusable)
	}
}

func (cp *CachedPublication) generatePositions(ctx context.Context, stored *positionsCache, generated *fetcher.BytesResource, reusable bool) (fetcher.Resource, *fetcher.ResourceError) {
	// The toolkit initializes its grouped locators lazily without locking.
	// Serialize that work even for aliases, but never hold a lock during I/O
	// to the client. Each response needs its own mutable BytesResource.
	cp.positionsMu.Lock()
	if err := ctx.Err(); err != nil {
		// The client left while this request was queued.
		cp.positionsMu.Unlock()
		return generated, fetcher.Other(err)
	}
	if stored.oversized {
		// Never stored, and the lazy state is ready: no reason to queue.
		cp.positionsMu.Unlock()
		_, err := generated.Read(ctx, 0, 0)
		return generated, err
	}
	defer cp.positionsMu.Unlock()
	if data := stored.data; reusable && data != nil {
		generated.Close()
		return fetcher.NewBytesResource(pub.PositionsLink, func() []byte { return data }), nil
	}
	data, err := generated.Read(ctx, 0, 0)
	if err != nil {
		return generated, err
	}
	if len(data) > maxPositionsBytes {
		stored.oversized = true
	} else if reusable && ctx.Err() == nil {
		stored.data = make([]byte, len(data))
		copy(stored.data, data)
	}
	return generated, nil
}
