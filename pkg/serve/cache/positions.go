package cache

import (
	"context"

	"github.com/nohles/go-toolkit/pkg/fetcher"
	"github.com/nohles/go-toolkit/pkg/manifest"
	"github.com/nohles/go-toolkit/pkg/parser/epub"
	"github.com/nohles/go-toolkit/pkg/pub"
)

const maxPositionsBytes = 256 << 10

// AssetResourceLocked requires Mu for reading. Always resolve the resource
// normally, including on hits. Only the EPUB service's lazy JSON is reusable.
func (cp *CachedPublication) AssetResourceLocked(ctx context.Context, link manifest.Link, canonical bool) (fetcher.Resource, *fetcher.ResourceError) {
	res := cp.Publication.Get(ctx, link)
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
	return cp.positionsResource(ctx, generated, reusable)
}

func (cp *CachedPublication) positionsResource(ctx context.Context, generated *fetcher.BytesResource, reusable bool) (fetcher.Resource, *fetcher.ResourceError) {
	// The toolkit initializes its grouped locators lazily without locking.
	// Serialize that work even for aliases, but never hold a lock during I/O
	// to the client. Each response needs its own mutable BytesResource.
	cp.positionsMu.Lock()
	defer cp.positionsMu.Unlock()
	if data := cp.positionsJSON; reusable && data != nil {
		generated.Close()
		return fetcher.NewBytesResource(pub.PositionsLink, func() []byte { return data }), nil
	}
	data, err := generated.Read(ctx, 0, 0)
	if reusable && err == nil && ctx.Err() == nil && len(data) <= maxPositionsBytes {
		cp.positionsJSON = make([]byte, len(data))
		copy(cp.positionsJSON, data)
	}
	return generated, err
}
