package httpapi

import (
	"testing"

	"github.com/greenlogles/fileyard/internal/index"
)

func TestMergeContentHits(t *testing.T) {
	hit := func(id string, content bool) index.SearchHit {
		return index.SearchHit{Entry: index.Entry{ID: id}, ContentMatch: content}
	}
	for _, tc := range []struct {
		name           string
		byName, byText []index.SearchHit
		want           []string
	}{
		{"no text hits", []index.SearchHit{hit("a", false)}, nil, []string{"a"}},
		{"text only", nil, []index.SearchHit{hit("b", true)}, []string{"b"}},
		// A file matched by both stays where the name match put it, once.
		{"overlap", []index.SearchHit{hit("a", false), hit("b", false)},
			[]index.SearchHit{hit("b", true), hit("c", true)}, []string{"a", "b", "c"}},
	} {
		got := mergeContentHits(tc.byName, tc.byText)
		var ids []string
		for _, h := range got {
			ids = append(ids, h.ID)
		}
		if len(ids) != len(tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, ids, tc.want)
		}
		for i := range ids {
			if ids[i] != tc.want[i] {
				t.Fatalf("%s: got %v, want %v", tc.name, ids, tc.want)
			}
		}
		for _, h := range got {
			if h.ID == "b" && tc.name == "overlap" && h.ContentMatch {
				t.Errorf("%s: a file matched by name was relabelled as a content match", tc.name)
			}
		}
	}
}
