package markdown

import (
	"crypto/sha256"
	"encoding/hex"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
)

// cacheKey identifies a render: comment_id keeps caches per-comment so
// editing one comment never invalidates another's entry; bodyHash
// invalidates the cache when an edit replaces the body.
type cacheKey struct {
	CommentID string
	BodyHash  string
}

const cacheCapacity = 1000

var htmlCache *lru.Cache[cacheKey, string]

func init() {
	c, err := lru.New[cacheKey, string](cacheCapacity)
	if err != nil {
		panic("markdown: lru init: " + err.Error())
	}
	htmlCache = c
	gitcaches.Register(c.Purge)
}

func keyFor(commentID, body string) cacheKey {
	sum := sha256.Sum256([]byte(body))
	return cacheKey{CommentID: commentID, BodyHash: hex.EncodeToString(sum[:])}
}
