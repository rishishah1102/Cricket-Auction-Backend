package live

import (
	"hash/fnv"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
)

// shuffleKey is a stable per-auction hash of a player id, so every admin and
// every restart sees the same order within a set.
func shuffleKey(auctionID, playerID bson.ObjectID) uint64 {
	var buf [24]byte
	copy(buf[:12], auctionID[:])
	copy(buf[12:], playerID[:])
	h := fnv.New64a()
	_, _ = h.Write(buf[:])
	return h.Sum64()
}

// NextPlayer picks the next player to put on the block. Sets run in order of
// the smallest player number they still hold; inside a set the order is the
// stable hash. Skipped players come last, in the order they were skipped.
// ok is false when items is empty.
func NextPlayer(auctionID bson.ObjectID, items []player.QueueItem, skipped []bson.ObjectID) (bson.ObjectID, bool) {
	isSkipped := func(id bson.ObjectID) bool {
		for _, s := range skipped {
			if s == id {
				return true
			}
		}
		return false
	}

	// The first set is the one holding the smallest number among the
	// players that are not skipped.
	found := false
	var set string
	minNum := 0
	for i := range items {
		it := &items[i]
		if !isSkipped(it.ID) && (!found || it.Number < minNum) {
			found, set, minNum = true, it.Set, it.Number
		}
	}
	if found {
		var pick bson.ObjectID
		var pickKey uint64
		pickNum := 0
		picked := false
		for i := range items {
			it := &items[i]
			if it.Set != set || isSkipped(it.ID) {
				continue
			}
			k := shuffleKey(auctionID, it.ID)
			if !picked || k < pickKey || (k == pickKey && it.Number < pickNum) {
				pick, pickKey, pickNum, picked = it.ID, k, it.Number, true
			}
		}
		return pick, true
	}

	// Only skipped players remain: take the first skipped id still queued.
	for _, s := range skipped {
		for i := range items {
			if items[i].ID == s {
				return s, true
			}
		}
	}
	return bson.ObjectID{}, false
}
