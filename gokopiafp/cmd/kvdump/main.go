// kvdump inspects a KopiaBrowser metadata store (bbolt) read-only. Against a
// live domain's store it can't take the lock: it waits 3 s and exits with
// "timeout", leaving the domain undisturbed. Point it at a clone instead
// (cp -c, clonefile). See prompts/runbook.md §4.
//
// Usage:
//
//	kvdump -store <path-to-store.bbolt>                 # all records, ndjson
//	kvdump -store … -item <itemID>                      # one record
//	kvdump -store … -children <itemID>                  # live children of a directory
//	kvdump -store … -meta                               # meta bucket (anchors, seq)
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	bolt "go.etcd.io/bbolt"
)

func main() {
	storePath := flag.String("store", "", "path to store.bbolt (required)")
	item := flag.String("item", "", "dump a single item record")
	children := flag.String("children", "", "list live children of a directory item")
	meta := flag.Bool("meta", false, "dump the meta bucket")
	flag.Parse()

	if *storePath == "" {
		flag.Usage()
		os.Exit(2)
	}

	db, err := bolt.Open(*storePath, 0o600, &bolt.Options{ReadOnly: true, Timeout: 3 * time.Second})
	if err != nil {
		fmt.Fprintf(os.Stderr, "kvdump: opening %s: %v\n", *storePath, err)
		os.Exit(1)
	}
	defer db.Close() //nolint:errcheck

	err = db.View(func(tx *bolt.Tx) error {
		if *meta {
			b := tx.Bucket([]byte("meta"))
			if b == nil {
				return fmt.Errorf("no meta bucket")
			}

			return b.ForEach(func(k, v []byte) error {
				fmt.Printf("%s\t%s\n", k, v)
				return nil
			})
		}

		items := tx.Bucket([]byte("items"))
		if items == nil {
			return fmt.Errorf("no items bucket")
		}

		if *item != "" {
			v := items.Get([]byte(*item))
			if v == nil {
				return fmt.Errorf("no item %q", *item)
			}

			fmt.Println(string(v))

			return nil
		}

		return items.ForEach(func(_, v []byte) error {
			if *children != "" {
				var rec struct {
					Parent    string `json:"parent"`
					Tombstone bool   `json:"tombstone"`
				}

				if err := json.Unmarshal(v, &rec); err != nil {
					return err
				}

				if rec.Parent != *children || rec.Tombstone {
					return nil
				}
			}

			fmt.Println(string(v))

			return nil
		})
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "kvdump: %v\n", err)
		os.Exit(1)
	}
}
