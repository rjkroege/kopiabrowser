package gokopiafp

// perf-improvement #3: a Repo holds independent read and upload handles so a
// long upload doesn't contend with reification. This checks the two handles are
// distinct and that content written through the upload handle is reifiable
// through the read handle afterwards (the read handle is refreshed once the
// snapshot commits).

import (
	"strings"
	"testing"
	"time"
)

func TestSeparateReadUploadHandles(t *testing.T) {
	ctx, r := openTestRepo(t)

	if r.read == nil || r.upload == nil {
		t.Fatal("read/upload handle not opened")
	}
	if r.read == r.upload {
		t.Fatal("read and upload share one handle; they must be independent")
	}

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	id := registerPath(t, ctx, r, st, latest.RootEntry, "docs/notes/meeting-02.md")

	const content = "written via the upload handle, read via the read handle\n"
	if err := st.UpdateContent(id, strings.NewReader(content), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	res, err := r.CreateSnapshot(ctx, st, uniqueSource(t), "handles", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	// Reification through the read handle must see content the upload handle just
	// wrote (proves the post-snapshot read-handle refresh works).
	entry := lookup(t, ctx, r, res.Manifest.RootEntry, "docs/notes/meeting-02.md")

	buf := make([]byte, len(content)+8)
	n, err := r.ReadFile(ctx, entry, 0, buf)
	if err != nil || string(buf[:n]) != content {
		t.Errorf("read-handle reification = %q, %v; want %q", buf[:n], err, content)
	}
}
