package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
)

// The chart's series: prompts/080 W7.1's backlog buckets (fpdb.Backlog).
// The first six don't overlap; "ours, not committed" and "retrying" are
// shown alongside, not added to them.
const (
	bucketWaitingOnParent = "local → extension: waiting on parent"
	bucketScheduled       = "local → extension: scheduled"
	bucketDeleting        = "local → extension: deleting"
	bucketLocalOther      = "local → extension: other"
	bucketToDisk          = "extension → disk"
	bucketUnclassified    = "unclassified"
	bucketNotCommitted    = "ours, not committed"
	bucketRetrying        = "retrying"
)

// pollReconciliation samples fileproviderd's backlog for KopiaBrowser's
// domains every interval: each sample clones each domain's database
// (fpdb.Clone: cp -c of db-wal then db, quick_check) and computes the W7
// buckets on the clone. fileproviderd's own files are never opened.
//
// Which databases:
//   - explicitDB != "": that file, trusted as given (the dashboard says so);
//   - otherwise domainArg (a DomainConfig.id or display name), or every
//     mounted KopiaBrowser domain when it's "", each located by its xattr
//     (fpdb.Locate). Domains are re-resolved on every sample, so a removed
//     or re-added domain is picked up without a restart.
//
// Several domains' buckets are summed.
func pollReconciliation(ctx context.Context, explicitDB, domainArg string, interval time.Duration, store *Store) {
	var lastErr string

	sample := func() {
		s, src, err := sampleReconciliation(ctx, explicitDB, domainArg)
		store.SetReconciliationSource(src)

		if err != nil {
			if err.Error() != lastErr { // log a persisting failure once
				log.Printf("backlogserver: reconciliation sample: %v", err)
			}

			lastErr = err.Error()

			return
		}

		lastErr = ""

		store.AddReconciliation(s)
	}

	sample()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sample()
		}
	}
}

// sampleReconciliation takes one sample. src describes where it came from,
// for the dashboard, whether or not the sample worked.
func sampleReconciliation(ctx context.Context, explicitDB, domainArg string) (ReconciliationSample, ReconciliationSource, error) {
	type target struct{ label, path string }

	var (
		targets []target
		src     ReconciliationSource
	)

	if explicitDB != "" {
		src.Explicit = true
		targets = []target{{explicitDB, explicitDB}}
	} else {
		var doms []fpdb.Domain

		if domainArg != "" {
			d, err := fpdb.Resolve(domainArg)
			if err != nil {
				src.Error = err.Error()
				return ReconciliationSample{}, src, err
			}

			doms = []fpdb.Domain{d}
		} else {
			var err error
			if doms, err = fpdb.Mounted(); err != nil {
				src.Error = err.Error()
				return ReconciliationSample{}, src, err
			}

			if len(doms) == 0 {
				err := fmt.Errorf("no KopiaBrowser domain is mounted")
				src.Error = err.Error()

				return ReconciliationSample{}, src, err
			}
		}

		for _, d := range doms {
			p, err := fpdb.Locate(d.ID)
			if err != nil {
				src.Error = err.Error()
				return ReconciliationSample{}, src, err
			}

			label := d.Name
			if label == "" {
				label = d.ID
			}

			targets = append(targets, target{label, p})
		}
	}

	s := ReconciliationSample{Time: time.Now(), Buckets: map[string]int{}}

	for _, t := range targets {
		src.Domains = append(src.Domains, t.label)
		src.Paths = append(src.Paths, t.path)

		b, err := backlogOf(ctx, t.path)
		if err != nil {
			err = fmt.Errorf("%s: %w", t.label, err)
			src.Error = err.Error()

			return ReconciliationSample{}, src, err
		}

		addBacklog(s.Buckets, b)
	}

	src.OK = true

	return s, src, nil
}

func backlogOf(ctx context.Context, dbPath string) (*fpdb.Backlog, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	db, err := fpdb.Clone(ctx, dbPath, "")
	if err != nil {
		return nil, err
	}
	defer db.Close() //nolint:errcheck

	if _, err := db.CheckRevision(ctx, false); err != nil {
		return nil, err
	}

	return db.Backlog(ctx)
}

func addBacklog(buckets map[string]int, b *fpdb.Backlog) {
	l := b.LocalToExtension
	buckets[bucketWaitingOnParent] += l.WaitingOnParent
	buckets[bucketScheduled] += l.Scheduled
	buckets[bucketDeleting] += l.Deleting
	buckets[bucketLocalOther] += l.Rest
	buckets[bucketToDisk] += b.ExtensionToDisk
	buckets[bucketUnclassified] += b.Other
	buckets[bucketNotCommitted] += b.NotCommitted
	buckets[bucketRetrying] += len(b.Retrying)
}
