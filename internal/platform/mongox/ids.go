package mongox

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

// IsDuplicateKey reports whether err is a unique-index violation.
func IsDuplicateKey(err error) bool { return mongo.IsDuplicateKeyError(err) }

// ParseID converts s to an ObjectID; field names the offending input.
func ParseID(s, field string) (bson.ObjectID, error) {
	id, err := bson.ObjectIDFromHex(s)
	if err != nil {
		return bson.ObjectID{}, apperr.Validation(map[string]string{field: "is not a valid id"})
	}
	return id, nil
}

// Now returns the current UTC time truncated to milliseconds (Mongo precision).
func Now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
