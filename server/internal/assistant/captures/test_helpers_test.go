package captures

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
)

// sortHost embeds Host so read-only test fakes satisfy the full platform surface without implementing unused
// methods; the read paths under test only touch Store/Logf/Handle.
type sortHost struct {
	Host
}

func testNormalCategories(cats []string) ([]string, bool) {
	return infotagcap.Normalize(cats, []string{"health", "finance", "relationships", "emotion", "legal_id"})
}

func testTrack(_ context.Context, slug string) (Track, bool) {
	if slug != "qa-plain" {
		return nil, false
	}
	return titledTrack{slugTrack{slug: slug}, "QA plain"}, true
}

func testAllowUserOnly(http.ResponseWriter, *http.Request) bool { return true }

// slugTrack is a track that has only its slug.
type slugTrack struct {
	Track
	slug string
}

func (t slugTrack) Slug() string { return t.slug }
