package cache

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nohles/go-toolkit/pkg/manifest"
	"github.com/nohles/go-toolkit/pkg/util/url"
	"github.com/readium/cli/pkg/serve/session"
	"github.com/stretchr/testify/require"
)

func assetLink(href, title string) manifest.Link {
	return manifest.Link{Href: manifest.MustNewHREFFromString(href, false), Title: title}
}

func TestAssetLinkMatchesToolkit(t *testing.T) {
	target := assetLink("a/b", "later")
	first := assetLink("a/b", "first")
	for _, tc := range []struct {
		name    string
		before  manifest.Link
		request string
	}{
		{"normalized duplicate", assetLink("a/./%62", "first"), "a/b"},
		{"escaped slash", assetLink("a%2Fb", "escaped"), "a/b"},
		{"escaped request", first, "a%2Fb"},
		{"template", manifest.Link{Href: manifest.MustNewHREFFromString("a/b{?q}", true), Title: "template"}, "a/b"},
		{"template parameters", manifest.Link{Href: manifest.MustNewHREFFromString("a/b{?q}", true), Title: "template"}, "a/b?q=x"},
		{"child", manifest.Link{Href: manifest.MustNewHREFFromString("parent", false), Children: manifest.LinkList{first}}, "a/b"},
		{"alternate", manifest.Link{Href: manifest.MustNewHREFFromString("parent", false), Alternates: manifest.LinkList{first}}, "a/b"},
		{"query", assetLink("a/b?q=1", "query"), "a/b?q=1&x=2"},
		{"fragment", first, "a/b#loc"},
		{"resource", first, "style.css"},
		{"missing", first, "private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := testPublication(t)
			cp.Manifest.ReadingOrder = manifest.LinkList{assetLink("prefix", "prefix"), tc.before, target}
			cp.Manifest.Resources = manifest.LinkList{assetLink("style.css", "resource")}
			href := url.MustURLFromString(tc.request)
			cp.Mu.RLock()
			defer cp.Mu.RUnlock()
			require.Equal(t, cp.Publication.LinkWithHref(href), cp.AssetLinkLocked(href))
		})
	}
}

func TestAssetLinkBoundsAndRefresh(t *testing.T) {
	cp := testPublication(t)
	for i := range maxAssetLinks + 1 {
		cp.Manifest.ReadingOrder = append(cp.Manifest.ReadingOrder, assetLink(fmt.Sprint(i), "page"))
	}
	lookup := func(s string) *manifest.Link {
		cp.Mu.RLock()
		defer cp.Mu.RUnlock()
		return cp.AssetLinkLocked(url.MustURLFromString(s))
	}
	cp.Remote = true
	require.NotNil(t, lookup("0"))
	require.Nil(t, cp.assets.byPath)
	cp.Remote = false
	require.NotNil(t, lookup(fmt.Sprint(maxAssetLinks)))
	require.Len(t, cp.assets.byPath, maxAssetLinks)
	cp.RefreshSession(&session.ReadingSessionDocument{})
	require.Nil(t, cp.assets.byPath)
	cp.Manifest.ReadingOrder = manifest.LinkList{assetLink("new", "new"), assetLink(strings.Repeat("a", maxAssetPathBytes), "long"), assetLink("end", "end")}
	require.Equal(t, "end", lookup("end").Title)
	require.Equal(t, map[string]int{"new": 0}, cp.assets.byPath)
}

func TestAssetLinkConcurrentRefresh(t *testing.T) {
	cp := testPublication(t)
	cp.Manifest.ReadingOrder = manifest.LinkList{assetLink("a", "first"), assetLink("a", "second")}
	href := url.MustURLFromString("a")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				cp.Mu.RLock()
				link := cp.AssetLinkLocked(href)
				if link == nil || link.Title != "first" {
					t.Error("lost first match")
				}
				cp.Mu.RUnlock()
			}
		})
	}
	for range 100 {
		cp.RefreshSession(&session.ReadingSessionDocument{})
	}
	wg.Wait()
}

// A warm hit should cost the same at either end of a long reading order.
func TestAssetLinkAllocationsIndependentOfPosition(t *testing.T) {
	cp := testPublication(t)
	for i := range 500 {
		cp.Manifest.ReadingOrder = append(cp.Manifest.ReadingOrder, assetLink(fmt.Sprintf("chapter-%03d.xhtml", i), ""))
	}
	cp.Mu.RLock()
	defer cp.Mu.RUnlock()
	allocations := func(path string) float64 {
		href := url.MustURLFromString(path)
		require.NotNil(t, cp.AssetLinkLocked(href))
		return testing.AllocsPerRun(20, func() { cp.AssetLinkLocked(href) })
	}
	first := allocations("chapter-000.xhtml")
	last := allocations("chapter-499.xhtml")
	require.LessOrEqual(t, last, first+1)
}
