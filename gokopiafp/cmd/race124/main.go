// Command race124 is prompts/124 action A2's live test driver, run on the
// VM guest against a repo on the slow storage server (prompts/127).
//
//	race124 mutate  -mounts DIR -subs docs,code,... -rounds M -gap 45s -log LOG
//	race124 analyze -config CFG -password PW -source SRC -subs docs,code,... -log LOG [-mounts DIR]
//
// mutate writes into each subdomain's mount through the file system, as
// Finder would, with a pattern that is a deterministic function of
// (subdomain, round): round r in subdomain d creates d/m124/rNNN.txt
// containing "d r\n" and rewrites d/m124/last.txt with the same line. All
// subdomains are written at once each round, so their debounce windows end
// together. Each write is logged as one JSON line.
//
// analyze opens the repo read-only, lists every snapshot of the kTLD, and
// for each computes which rounds are visible in each subdomain's subtree.
// It reports:
//   - lost in latest: a round present in an earlier snapshot but missing
//     from a later one, in the same subdomain (the 124 bug);
//   - never committed: a logged round that no snapshot contains;
//   - reverted in mount (with -mounts): a round the mutator wrote into a
//     mount that the mount no longer shows (124 (b)); also prints, as
//     information, a mount whose m124 differs from the latest snapshot's.
//
// Exit status 1 when any loss or revert is found.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

type logEntry struct {
	Round     int       `json:"round"`
	Subdomain string    `json:"subdomain"`
	Time      time.Time `json:"time"`
	Err       string    `json:"err,omitempty"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: race124 mutate|analyze [flags]")
		os.Exit(2)
	}

	switch os.Args[1] {
	case "mutate":
		mutate(os.Args[2:])
	case "analyze":
		os.Exit(analyze(os.Args[2:]))
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
}

func roundName(r int) string { return fmt.Sprintf("r%03d.txt", r) }

func content(sub string, r int) string { return fmt.Sprintf("%s %d\n", sub, r) }

// mountDir is the CloudStorage folder of subdomain sub: the app names each
// "<prefix>-<subpath>" (importConfigSubpaths), and File Provider prefixes
// the app's name.
func mountDir(mounts, prefix, sub string) string {
	return filepath.Join(mounts, "KopiaBrowser-"+prefix+"-"+sub)
}

func mutate(args []string) {
	fs := flag.NewFlagSet("mutate", flag.ExitOnError)
	mounts := fs.String("mounts", filepath.Join(os.Getenv("HOME"), "Library/CloudStorage"), "CloudStorage directory")
	prefix := fs.String("prefix", "R124", "subdomain display-name prefix")
	subs := fs.String("subs", "docs,code,media,meta", "comma-separated subpaths")
	rounds := fs.Int("rounds", 5, "number of rounds")
	first := fs.Int("first", 1, "first round number (to continue a run)")
	gap := fs.Duration("gap", 45*time.Second, "time between rounds")
	logPath := fs.String("log", "race124.log", "JSON-lines log of every write (appended)")
	fs.Parse(args) //nolint:errcheck

	lf, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Fatal(err)
	}
	defer lf.Close()

	var mu sync.Mutex

	enc := json.NewEncoder(lf)

	for r := *first; r < *first+*rounds; r++ {
		var wg sync.WaitGroup

		for _, sub := range strings.Split(*subs, ",") {
			wg.Add(1)

			go func(sub string) {
				defer wg.Done()

				e := logEntry{Round: r, Subdomain: sub, Time: time.Now().UTC()}

				if err := writeRound(mountDir(*mounts, *prefix, sub), sub, r); err != nil {
					e.Err = err.Error()
					log.Printf("round %d %s: %v", r, sub, err)
				}

				mu.Lock()
				enc.Encode(e) //nolint:errcheck
				mu.Unlock()
			}(sub)
		}

		wg.Wait()
		log.Printf("round %d written", r)

		if r < *first+*rounds-1 {
			time.Sleep(*gap)
		}
	}
}

func writeRound(dir, sub string, r int) error {
	d := filepath.Join(dir, "m124")
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}

	c := []byte(content(sub, r))
	if err := os.WriteFile(filepath.Join(d, roundName(r)), c, 0o644); err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(d, "last.txt"), c, 0o644)
}

// view is what one snapshot shows of one subdomain.
type view struct {
	rounds map[int]bool
	last   string
}

func analyze(args []string) int {
	fs := flag.NewFlagSet("analyze", flag.ExitOnError)
	config := fs.String("config", "", "kopia config file of the test repo")
	password := fs.String("password", "test-password", "repo password")
	source := fs.String("source", "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source", "kTLD")
	subs := fs.String("subs", "docs,code,media,meta", "comma-separated subpaths")
	logPath := fs.String("log", "race124.log", "mutate's log")
	mounts := fs.String("mounts", "", "CloudStorage directory; when set, compare each mount with the latest snapshot")
	prefix := fs.String("prefix", "R124", "subdomain display-name prefix")
	fs.Parse(args) //nolint:errcheck

	ctx := context.Background()

	r, err := gokopiafp.OpenRepository(ctx, *config, *password)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close(ctx) //nolint:errcheck

	written := map[string]map[int]time.Time{} // sub -> round -> write time

	if f, err := os.Open(*logPath); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var e logEntry
			if json.Unmarshal(sc.Bytes(), &e) == nil && e.Err == "" {
				if written[e.Subdomain] == nil {
					written[e.Subdomain] = map[int]time.Time{}
				}

				written[e.Subdomain][e.Round] = e.Time
			}
		}
		f.Close()
	} else {
		log.Printf("no mutate log (%v); 'never committed' not checked", err)
	}

	infos, err := r.ListSnapshotManifests(ctx, *source)
	if err != nil {
		log.Fatal(err)
	}

	subList := strings.Split(*subs, ",")
	views := make([]map[string]view, len(infos))

	for i, info := range infos {
		views[i] = map[string]view{}

		for _, sub := range subList {
			v, err := readView(ctx, r, info.RootEntry, sub)
			if err != nil {
				log.Fatalf("snapshot %s, %s: %v", info.ID, sub, err)
			}

			views[i][sub] = v
		}
	}

	fmt.Printf("%d snapshots of %s\n", len(infos), *source)

	for i, info := range infos {
		var parts []string
		for _, sub := range subList {
			parts = append(parts, fmt.Sprintf("%s=%s", sub, roundsString(views[i][sub].rounds)))
		}

		fmt.Printf("  %2d %s %s  %s\n", i, info.StartTime.UTC().Format("15:04:05.000"), info.ID[:8], strings.Join(parts, " "))
	}

	lost, never, reverted := 0, 0, 0

	// lost in latest: present in snapshot i, missing in a later snapshot j.
	for _, sub := range subList {
		reported := map[int]bool{}

		for i := range infos {
			for round := range views[i][sub].rounds {
				for j := i + 1; j < len(infos); j++ {
					if !views[j][sub].rounds[round] && !reported[round] {
						reported[round] = true
						lost++

						fmt.Printf("LOST: %s round %d in snapshot %d (%s) but not in later snapshot %d (%s)\n",
							sub, round, i, infos[i].ID[:8], j, infos[j].ID[:8])
					}
				}
			}
		}
	}

	if len(infos) > 0 {
		latest := views[len(infos)-1]

		for sub, rounds := range written {
			for round := range rounds {
				seen := false

				for i := range infos {
					if views[i][sub].rounds[round] {
						seen = true

						break
					}
				}

				if !seen {
					never++

					fmt.Printf("NEVER COMMITTED: %s round %d\n", sub, round)
				}
			}
		}

		if *mounts != "" {
			for _, sub := range subList {
				mv, err := mountView(mountDir(*mounts, *prefix, sub))
				if err != nil {
					fmt.Printf("mount %s: %v (treated as empty)\n", sub, err)
				}

				// reverted in mount (124 (b)): the mutator wrote the round into
				// this mount, and the mount no longer shows it.
				var gone []int
				for round := range written[sub] {
					if !mv.rounds[round] {
						gone = append(gone, round)
					}
				}

				if len(gone) > 0 {
					sort.Ints(gone)
					reverted++

					fmt.Printf("REVERTED IN MOUNT: %s rounds %v written but no longer in the mount (mount=%s)\n",
						sub, gone, roundsString(mv.rounds))
				}

				lv := latest[sub]
				if roundsString(mv.rounds) != roundsString(lv.rounds) || mv.last != lv.last {

					fmt.Printf("MOUNT DIFFERS: %s mount=%s last=%q latest=%s last=%q\n",
						sub, roundsString(mv.rounds), mv.last, roundsString(lv.rounds), lv.last)
				}
			}
		}
	}

	fmt.Printf("summary: lost=%d never-committed=%d reverted-in-mount=%d (subdomains)\n", lost, never, reverted)

	if lost+reverted > 0 {
		return 1
	}

	return 0
}

func readView(ctx context.Context, r *gokopiafp.Repo, root []byte, sub string) (view, error) {
	v := view{rounds: map[int]bool{}}

	dir, err := gokopiafp.DescendVia(ctx, r, root, sub+"/m124")
	if err != nil {
		// Not there yet: the mutator hasn't committed into this subdomain.
		return v, nil //nolint:nilerr
	}

	children, err := r.ReadDir(ctx, dir)
	if err != nil {
		return v, err
	}

	for _, c := range children {
		de, err := gokopiafp.DecodeDirEntry(c)
		if err != nil {
			return v, err
		}

		var n int
		if _, err := fmt.Sscanf(de.Name, "r%d.txt", &n); err == nil {
			v.rounds[n] = true
		}

		if de.Name == "last.txt" {
			buf := make([]byte, 256)

			n, err := r.ReadFile(ctx, c, 0, buf)
			if err != nil && !errors.Is(err, io.EOF) {
				return v, err
			}

			v.last = string(buf[:n])
		}
	}

	return v, nil
}

func mountView(dir string) (view, error) {
	v := view{rounds: map[int]bool{}}

	ents, err := os.ReadDir(filepath.Join(dir, "m124"))
	if err != nil {
		return v, err
	}

	for _, e := range ents {
		var n int
		if _, err := fmt.Sscanf(e.Name(), "r%d.txt", &n); err == nil {
			v.rounds[n] = true
		}
	}

	b, err := os.ReadFile(filepath.Join(dir, "m124", "last.txt"))
	if err == nil {
		v.last = string(b)
	}

	return v, nil
}

func roundsString(m map[int]bool) string {
	if len(m) == 0 {
		return "{}"
	}

	ks := make([]int, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}

	sort.Ints(ks)

	ss := make([]string, len(ks))
	for i, k := range ks {
		ss[i] = fmt.Sprint(k)
	}

	return "{" + strings.Join(ss, ",") + "}"
}
