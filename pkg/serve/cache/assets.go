package cache

import (
	"sync"

	"github.com/nohles/go-toolkit/pkg/manifest"
	"github.com/nohles/go-toolkit/pkg/util/url"
)

// Bound both map overhead and normalized path storage per publication.
const (
	maxAssetLinks     = 2048
	maxAssetPathBytes = 128 << 10
)

type assetIndex struct {
	once   sync.Once
	byPath map[string]int
}

func plainAsset(u url.URL) bool {
	if _, ok := u.(url.RelativeURL); !ok {
		return false
	}
	raw := u.Raw()
	return raw.Host == "" && raw.User == nil && raw.RawQuery == "" && !raw.ForceQuery && raw.Fragment == ""
}

// AssetLinkLocked resolves a local asset using the same first-match order as
// Manifest.LinkWithHref. Callers must hold Mu for reading through resource acquisition.
func (cp *CachedPublication) AssetLinkLocked(href url.URL) *manifest.Link {
	if !cp.Remote && plainAsset(href) {
		cp.assets.once.Do(func() { cp.assets.build(cp.Manifest.ReadingOrder) })
		normalized := href.Normalize()
		if i, ok := cp.assets.byPath[normalized.Path()]; ok {
			link := &cp.Manifest.ReadingOrder[i]
			// Decoded paths can collide, notably for escaped slashes.
			if link.URL(nil, nil).Normalize().Equivalent(normalized) {
				return link
			}
		}
	}
	return cp.Publication.LinkWithHref(href)
}

func (idx *assetIndex) build(order manifest.LinkList) {
	idx.byPath = make(map[string]int)
	remaining := maxAssetPathBytes
	// Index only a simple prefix. Skipping a template or subtree could hide
	// an earlier match and incorrectly serve a later reading-order entry.
	for i := range min(len(order), maxAssetLinks) {
		link := &order[i]
		if link.Href.IsTemplated() || len(link.Children) != 0 || len(link.Alternates) != 0 {
			break
		}
		u := link.URL(nil, nil)
		if !plainAsset(u) {
			break
		}
		path := u.Normalize().Path()
		if len(path) > remaining {
			break
		}
		if _, found := idx.byPath[path]; !found {
			idx.byPath[path] = i
			remaining -= len(path)
		}
	}
}
