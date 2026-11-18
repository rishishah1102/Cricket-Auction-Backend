//go:build ignore

// dbtool edits the dev database directly for smoke scripts (mongosh is not
// installed). It reads .env from the working directory like the server does.
//
//	go run scripts/smoke/dbtool/main.go set   <collection> <id> '<json $set doc, extended JSON>'
//	go run scripts/smoke/dbtool/main.go setmany <collection> '<json filter>' '<json $set doc>'
//	go run scripts/smoke/dbtool/main.go count <collection> '<json filter, extended JSON>'
//	go run scripts/smoke/dbtool/main.go inc   <collection> <id> '<json $inc doc, extended JSON>'
//	go run scripts/smoke/dbtool/main.go del   <collection> <id>
//
// <id> is an ObjectID when it is 24 hex characters, else a string _id such as "fixture:2026-11".
//
// Example: set '{"wentLiveAt":{"$date":"2026-01-01T00:00:00Z"}}'
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func main() {
	_ = godotenv.Load()
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "usage: dbtool set <coll> <id> <json> | setmany <coll> <filter> <json> | count <coll> <json> | inc <coll> <id> <json> | del <coll> <id>")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client, err := mongo.Connect(options.Client().ApplyURI(os.Getenv("MONGODB_URI")))
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect failed")
		os.Exit(1)
	}
	defer client.Disconnect(context.Background())
	coll := client.Database(os.Getenv("DATABASE_NAME")).Collection(os.Args[2])

	switch os.Args[1] {
	case "set":
		if len(os.Args) != 5 {
			fmt.Fprintln(os.Stderr, "usage: dbtool set <coll> <id> <json>")
			os.Exit(2)
		}
		var doc bson.D
		if err := bson.UnmarshalExtJSON([]byte(os.Args[4]), false, &doc); err != nil {
			fmt.Fprintln(os.Stderr, "bad json:", err)
			os.Exit(2)
		}
		res, err := coll.UpdateOne(ctx, bson.D{{Key: "_id", Value: anyID(os.Args[3])}}, bson.D{{Key: "$set", Value: doc}})
		if err != nil {
			fmt.Fprintln(os.Stderr, "update failed:", err)
			os.Exit(1)
		}
		fmt.Printf("matched=%d modified=%d\n", res.MatchedCount, res.ModifiedCount)
	case "setmany":
		if len(os.Args) != 5 {
			fmt.Fprintln(os.Stderr, "usage: dbtool setmany <coll> <filter json> <set json>")
			os.Exit(2)
		}
		var filter, doc bson.D
		if err := bson.UnmarshalExtJSON([]byte(os.Args[3]), false, &filter); err != nil {
			fmt.Fprintln(os.Stderr, "bad filter json:", err)
			os.Exit(2)
		}
		if err := bson.UnmarshalExtJSON([]byte(os.Args[4]), false, &doc); err != nil {
			fmt.Fprintln(os.Stderr, "bad json:", err)
			os.Exit(2)
		}
		res, err := coll.UpdateMany(ctx, filter, bson.D{{Key: "$set", Value: doc}})
		if err != nil {
			fmt.Fprintln(os.Stderr, "update failed:", err)
			os.Exit(1)
		}
		fmt.Printf("matched=%d modified=%d\n", res.MatchedCount, res.ModifiedCount)
	case "count":
		var filter bson.D
		if err := bson.UnmarshalExtJSON([]byte(os.Args[3]), false, &filter); err != nil {
			fmt.Fprintln(os.Stderr, "bad json:", err)
			os.Exit(2)
		}
		n, err := coll.CountDocuments(ctx, filter)
		if err != nil {
			fmt.Fprintln(os.Stderr, "count failed:", err)
			os.Exit(1)
		}
		fmt.Println(n)
	case "inc":
		if len(os.Args) != 5 {
			fmt.Fprintln(os.Stderr, "usage: dbtool inc <coll> <id> <json>")
			os.Exit(2)
		}
		var doc bson.D
		if err := bson.UnmarshalExtJSON([]byte(os.Args[4]), false, &doc); err != nil {
			fmt.Fprintln(os.Stderr, "bad json:", err)
			os.Exit(2)
		}
		res, err := coll.UpdateOne(ctx, bson.D{{Key: "_id", Value: anyID(os.Args[3])}}, bson.D{{Key: "$inc", Value: doc}})
		if err != nil {
			fmt.Fprintln(os.Stderr, "inc failed:", err)
			os.Exit(1)
		}
		fmt.Printf("matched=%d modified=%d\n", res.MatchedCount, res.ModifiedCount)
	case "del":
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: dbtool del <coll> <id>")
			os.Exit(2)
		}
		res, err := coll.DeleteOne(ctx, bson.D{{Key: "_id", Value: anyID(os.Args[3])}})
		if err != nil {
			fmt.Fprintln(os.Stderr, "delete failed:", err)
			os.Exit(1)
		}
		fmt.Printf("deleted=%d\n", res.DeletedCount)
	default:
		fmt.Fprintln(os.Stderr, "unknown subcommand")
		os.Exit(2)
	}
}

// anyID returns an ObjectID for 24 hex characters, else the string itself.
func anyID(s string) any {
	if id, err := bson.ObjectIDFromHex(s); err == nil {
		return id
	}
	return s
}
