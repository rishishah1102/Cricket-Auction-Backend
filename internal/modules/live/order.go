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

func idIn(ids []bson.ObjectID, id bson.ObjectID) bool {
	for _, s := range ids {
		if s == id {
			return true
		}
	}
	return false
}

// pickInSet returns the non-skipped item of set with the smallest stable hash.
func pickInSet(auctionID bson.ObjectID, items []player.QueueItem, skipped []bson.ObjectID, set string) (bson.ObjectID, bool) {
	var pick bson.ObjectID
	var pickKey uint64
	pickNum := 0
	picked := false
	for i := range items {
		it := &items[i]
		if it.Set != set || idIn(skipped, it.ID) {
			continue
		}
		k := shuffleKey(auctionID, it.ID)
		if !picked || k < pickKey || (k == pickKey && it.Number < pickNum) {
			pick, pickKey, pickNum, picked = it.ID, k, it.Number, true
		}
	}
	return pick, picked
}

// NextPlayer picks the next player to put on the block. The set of the last
// lot (currentSet) is finished first: while it still has non-skipped players
// the pick comes from it, so a set is never split by gaps in player numbers.
// Otherwise the set holding the smallest queued number goes next. Inside a
// set the order is a stable hash of auction and player ids. Skipped players
// come last, in the order they were skipped. ok is false when items is empty.
func NextPlayer(auctionID bson.ObjectID, items []player.QueueItem, skipped []bson.ObjectID, currentSet string) (bson.ObjectID, bool) {
	if currentSet != "" {
		if id, ok := pickInSet(auctionID, items, skipped, currentSet); ok {
			return id, true
		}
	}

	found := false
	var set string
	minNum := 0
	for i := range items {
		it := &items[i]
		if !idIn(skipped, it.ID) && (!found || it.Number < minNum) {
			found, set, minNum = true, it.Set, it.Number
		}
	}
	if found {
		return pickInSet(auctionID, items, skipped, set)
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
