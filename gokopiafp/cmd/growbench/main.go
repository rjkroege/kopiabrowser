// growbench measures prefetch-cache whole-file growth against a real
// repository, the path a Download Now takes (prompts/128): N files fetched
// concurrently, each through prefetch.Cache.EnsureInto into a clone that is
// then deleted. Read-only against the repository.
//
// Usage:
//
//	growbench -config <kopia repository.config> -root <dir object ID> -path a/b
//	          [-max-gb 4.5] [-jobs 8] [-growth 8] [-readers 4] [-legacy] [-runs 2]
//
// -legacy reproduces the pre-128 behaviour: a Reader without OpenFile (one
// object open per 4 MB chunk, chunks one at a time) and -growth 4. Use the
// system kopia CLI's config so its content cache is the one warmed; keep
// -max-gb under that cache's size so the second run is a warm one.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kopia/kopia/repo/object"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
)

type file struct {
	name   string
	de     []byte
	object string
	size   int64
}

// legacyReader hides OpenFile, so prefetch falls back to ReadFile per chunk.
type legacyReader struct{ r *gokopiafp.Repo }

func (l legacyReader) ReadFile(ctx context.Context, de []byte, off int64, buf []byte) (int, error) {
	return l.r.ReadFile(ctx, de, off, buf)
}

func main() {
	configPath := flag.String("config", os.ExpandEnv("$HOME/Library/Application Support/kopia/repository.config"), "kopia repository config")
	root := flag.String("root", "", "directory object ID to start from (e.g. a snapshot root k…)")
	path := flag.String("path", "", "slash-separated directory under -root")
	maxGB := flag.Float64("max-gb", 4.5, "stop adding files past this many GB")
	minGB := flag.Float64("min-gb", 0, "skip files smaller than this many GB")
	jobs := flag.Int("jobs", 8, "concurrent file fetches (fileproviderd uses 8)")
	growth := flag.Int("growth", 0, "prefetch MaxConcurrentGrowth (0: default)")
	readers := flag.Int("readers", 0, "prefetch GrowReaders (0: default)")
	legacy := flag.Bool("legacy", false, "pre-128 reads: ReadFile per chunk, growth 4, 1 reader")
	runs := flag.Int("runs", 2, "runs, each with a fresh prefetch cache")
	flag.Parse()
	if *root == "" {
		log.Fatal("-root is required")
	}

	ctx := context.Background()
	r, err := gokopiafp.OpenRepository(ctx, *configPath, resolvePassword(*configPath))
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close(ctx) //nolint:errcheck

	files, err := listFiles(ctx, r, *root, *path, int64(*minGB*1e9), int64(*maxGB*1e9))
	if err != nil {
		log.Fatal(err)
	}
	var total int64
	for _, f := range files {
		total += f.size
	}
	fmt.Printf("%d files, %.2f GB\n", len(files), float64(total)/1e9)

	var rd prefetch.Reader = r
	opts := prefetch.Options{MaxConcurrentGrowth: *growth, GrowReaders: *readers}
	if *legacy {
		rd = legacyReader{r}
		opts = prefetch.Options{MaxConcurrentGrowth: 4, GrowReaders: 1}
	}

	for run := 1; run <= *runs; run++ {
		elapsed, err := fetchAll(ctx, rd, opts, files, *jobs)
		if err != nil {
			log.Fatalf("run %d: %v", run, err)
		}
		fmt.Printf("run %d: %.1f s, %.0f MB/s\n", run, elapsed.Seconds(), float64(total)/elapsed.Seconds()/1e6)
	}
}

func listFiles(ctx context.Context, r *gokopiafp.Repo, root, path string, minBytes, maxBytes int64) ([]file, error) {
	oid, err := object.ParseID(root)
	if err != nil {
		return nil, err
	}
	dir, err := gokopiafp.EncodeDirEntry(&snapshot.DirEntry{Name: "root", Type: snapshot.EntryTypeDirectory, ObjectID: oid})
	if err != nil {
		return nil, err
	}

	for _, name := range strings.Split(strings.Trim(path, "/"), "/") {
		if name == "" {
			continue
		}
		kids, err := r.ReadDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		dir = nil
		for _, k := range kids {
			de, err := gokopiafp.DecodeDirEntry(k)
			if err == nil && de.Name == name && de.Type == snapshot.EntryTypeDirectory {
				dir = k
				break
			}
		}
		if dir == nil {
			return nil, fmt.Errorf("no directory %q", name)
		}
	}

	kids, err := r.ReadDir(ctx, dir)
	if err != nil {
		return nil, err
	}
	var out []file
	var sum int64
	for _, k := range kids {
		de, err := gokopiafp.DecodeDirEntry(k)
		if err != nil || de.Type != snapshot.EntryTypeFile {
			continue
		}
		if de.FileSize < minBytes || sum+de.FileSize > maxBytes {
			continue
		}
		sum += de.FileSize
		out = append(out, file{name: de.Name, de: k, object: de.ObjectID.String(), size: de.FileSize})
	}

	return out, nil
}

func fetchAll(ctx context.Context, rd prefetch.Reader, opts prefetch.Options, files []file, jobs int) (time.Duration, error) {
	tmp, err := os.MkdirTemp("", "growbench")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmp) //nolint:errcheck

	c, err := prefetch.OpenOptions(filepath.Join(tmp, "prefetch"), opts, nil)
	if err != nil {
		return 0, err
	}
	defer c.Close() //nolint:errcheck

	work := make(chan int)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	start := time.Now()
	for range jobs {
		wg.Go(func() {
			for i := range work {
				f := files[i]
				dest := filepath.Join(tmp, fmt.Sprintf("out%d", i))
				t0 := time.Now()
				_, err := c.EnsureInto(ctx, rd, f.de, fmt.Sprintf("i%d", i), f.object, f.size, 0, f.size, dest)
				os.Remove(dest) //nolint:errcheck
				if err != nil {
					mu.Lock()
					if first == nil {
						first = fmt.Errorf("%s: %w", f.name, err)
					}
					mu.Unlock()
					continue
				}
				d := time.Since(t0).Seconds()
				fmt.Printf("  %-40.40s %6.2f GB %6.1f s %4.0f MB/s\n", f.name, float64(f.size)/1e9, d, float64(f.size)/d/1e6)
			}
		})
	}
	for i := range files {
		work <- i
	}
	close(work)
	wg.Wait()

	return time.Since(start), first
}

// resolvePassword: KOPIA_PASSWORD, else the system kopia CLI's persisted one.
func resolvePassword(configPath string) string {
	if v := os.Getenv("KOPIA_PASSWORD"); v != "" {
		return v
	}
	if pw, ok := systemKopiaPassword(configPath); ok {
		return pw
	}

	return ""
}
