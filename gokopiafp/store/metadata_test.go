package store

// Local metadata (prompts/112): xattrs and mode changed on an item are kept on
// the record until a snapshot folds them into its Base.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const baseWithAttrs = `{"name":"a.txt","type":"f","mode":"0644","obj":"kaaaa",` +
	`"attrs":{"x":{"org.liqui.keep":"a2VlcA=="},"btime":"2026-01-02T03:04:05Z"}}`

func TestSetMetadataOverridesBaseUntilCommit(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(baseWithAttrs))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	rec, _ := s.Get(id)
	if rec.Modified() || rec.EffectiveMode() != 0o644 || string(rec.EffectiveXattrs()["org.liqui.keep"]) != "keep" {
		t.Fatalf("clean record: modified=%v mode=%#o attrs=%+v", rec.Modified(), rec.EffectiveMode(), rec.EffectiveXattrs())
	}

	// chmod only: the xattrs keep the Base's value. (Birth time and flags are
	// never local; gokopiafp's TestSnapshotCarriesLocalMetadata covers them.)
	if changed, err := s.SetMetadata(id, nil, false, 0o755); err != nil || !changed {
		t.Fatalf("SetMetadata mode: changed=%v err=%v", changed, err)
	}

	rec, _ = s.Get(id)
	if !rec.Modified() || rec.Dirty || rec.ContentFile != "" {
		t.Fatalf("after chmod: modified=%v dirty=%v contentFile=%q; want a metadata-only modification", rec.Modified(), rec.Dirty, rec.ContentFile)
	}

	a := rec.EffectiveXattrs()
	if rec.EffectiveMode() != 0o755 || string(a["org.liqui.keep"]) != "keep" {
		t.Fatalf("after chmod: mode=%#o attrs=%+v", rec.EffectiveMode(), a)
	}

	// Replace the xattrs: the mode keeps the local value.
	tags := map[string][]byte{"com.apple.metadata:_kMDItemUserTags": []byte("red")}
	if _, err := s.SetMetadata(id, tags, true, 0); err != nil {
		t.Fatal(err)
	}

	rec, _ = s.Get(id)
	a = rec.EffectiveXattrs()

	if rec.EffectiveMode() != 0o755 || len(a) != 1 || string(a["com.apple.metadata:_kMDItemUserTags"]) != "red" {
		t.Fatalf("after xattrs: mode=%#o attrs=%+v", rec.EffectiveMode(), a)
	}

	// The same values again are no change.
	if changed, _ := s.SetMetadata(id, tags, true, 0o755); changed {
		t.Error("setting identical metadata reported a change")
	}

	// Commit: the uploaded entry carries the metadata, so the override goes.
	committed := `{"name":"a.txt","type":"f","mode":"0755","obj":"kaaaa","attrs":{"x":{"com.apple.metadata:_kMDItemUserTags":"cmVk"},"btime":"2026-01-02T03:04:05Z"}}`
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: json.RawMessage(committed)}, nil,
		map[string]uint64{id: rec.MetaGeneration}, "manifest-2", time.Now()); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	rec, _ = s.Get(id)
	if rec.Modified() || rec.MetaModified || rec.Xattrs != nil || rec.Mode != 0 {
		t.Fatalf("after commit: modified=%v metaModified=%v xattrs=%v mode=%#o; want a clean record", rec.Modified(), rec.MetaModified, rec.Xattrs, rec.Mode)
	}

	if rec.EffectiveMode() != 0o755 || string(rec.EffectiveXattrs()["com.apple.metadata:_kMDItemUserTags"]) != "red" {
		t.Fatalf("after commit: mode=%#o attrs=%+v; want them from the new Base", rec.EffectiveMode(), rec.EffectiveXattrs())
	}
}

func TestSetMetadataBackToBaseIsClean(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(baseWithAttrs))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetMetadata(id, nil, false, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetMetadata(id, nil, false, 0o644); err != nil {
		t.Fatal(err)
	}

	if rec, _ := s.Get(id); rec.Modified() {
		t.Errorf("chmod back to the base mode left the record modified: %+v", rec)
	}
}

func TestMetadataChangedDuringUploadStaysModified(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(baseWithAttrs))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetMetadata(id, nil, false, 0o755); err != nil {
		t.Fatal(err)
	}

	rec, _ := s.Get(id)
	captured := rec.MetaGeneration

	// A second change lands while the snapshot of the first is uploading.
	if _, err := s.SetMetadata(id, nil, false, 0o700); err != nil {
		t.Fatal(err)
	}

	committed := `{"name":"a.txt","type":"f","mode":"0755","obj":"kaaaa"}`
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: json.RawMessage(committed)}, nil,
		map[string]uint64{id: captured}, "manifest-2", time.Now()); err != nil {
		t.Fatal(err)
	}

	rec, _ = s.Get(id)
	if !rec.Modified() || rec.EffectiveMode() != 0o700 {
		t.Fatalf("mid-upload chmod lost: modified=%v mode=%#o", rec.Modified(), rec.EffectiveMode())
	}
}

func TestCreatedFileMetadataFoldsIntoBase(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.CreateFile(RootID, "new.sh", strings.NewReader("#!/bin/sh\n"), 0o755, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetMetadata(id, map[string][]byte{"org.liqui.x": []byte("v")}, true, 0); err != nil {
		t.Fatal(err)
	}

	rec, _ := s.Get(id)
	if rec.EffectiveMode() != 0o755 || string(rec.EffectiveXattrs()["org.liqui.x"]) != "v" {
		t.Fatalf("created: mode=%#o attrs=%+v", rec.EffectiveMode(), rec.EffectiveXattrs())
	}

	committed := `{"name":"new.sh","type":"f","mode":"0755","obj":"kbbbb","attrs":{"x":{"org.liqui.x":"dg=="}}}`
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: json.RawMessage(committed)},
		map[string]uint64{id: rec.Generation}, map[string]uint64{id: rec.MetaGeneration}, "manifest-2", time.Now()); err != nil {
		t.Fatal(err)
	}

	rec, _ = s.Get(id)
	if rec.Modified() || rec.Xattrs != nil || rec.Mode != 0 || rec.EffectiveMode() != 0o755 {
		t.Fatalf("after commit: modified=%v xattrs=%v mode=%#o effective=%#o", rec.Modified(), rec.Xattrs, rec.Mode, rec.EffectiveMode())
	}
}

func TestContentEditKeepsBaseMode(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(`{"name":"run.sh","type":"f","mode":"0755","obj":"kaaaa"}`))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.UpdateContent(id, strings.NewReader("edited\n"), time.Now()); err != nil {
		t.Fatal(err)
	}

	if rec, _ := s.Get(id); rec.EffectiveMode() != 0o755 {
		t.Errorf("a content edit changed the mode to %#o; want the base 0755", rec.EffectiveMode())
	}
}

// A package's mark rides in its snapshot entry as PackageTypeXattr, so a
// record faulted in from the snapshot (a remount, a put-back) is a package
// again (prompts/110). Only a directory can be one.
func TestFaultedInPackageKeepsItsMark(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	nib := `{"name":"MainMenu.nib","type":"d","mode":"0755","obj":"kbbbb",` +
		`"attrs":{"x":{"org.liqui.kopiabrowser.packageType":"Y29tLmFwcGxlLmludGVyZmFjZWJ1aWxkZXIuZG9jdW1lbnQ="}}}`
	notDir := strings.Replace(strings.Replace(nib, `"type":"d"`, `"type":"f"`, 1), "MainMenu.nib", "odd.nib", 1)

	for _, tc := range []struct {
		name, entry, want string
		graft             bool
	}{
		{"register", nib, "com.apple.interfacebuilder.document", false},
		{"graft", strings.Replace(nib, "MainMenu.nib", "Grafted.nib", 1), "com.apple.interfacebuilder.document", true},
		{"file", notDir, "", false},
		{"plain dir", `{"name":"plain","type":"d","mode":"0755","obj":"kcccc"}`, "", false},
	} {
		register := s.Register
		if tc.graft {
			register = s.Graft
		}

		id, err := register(RootID, []byte(tc.entry))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		if rec, _ := s.Get(id); rec.PackageType != tc.want {
			t.Errorf("%s: PackageType = %q, want %q", tc.name, rec.PackageType, tc.want)
		}
	}
}

// prompts/182: a directory without the mark whose extension declares a
// package type (a .utm an app wrote on a real disk) is a package too, once a
// resolver is installed. The mark wins over the extension, only directories
// qualify, the lookup ignores case and is cached, and a record keeps the
// kind it was registered with when the resolver changes.
func TestPackageTypeByExtension(t *testing.T) {
	calls := map[string]int{}
	SetPackageTypeResolver(func(ext string) string {
		calls[ext]++
		if ext == "utm" {
			return "com.utmapp.utm"
		}

		return ""
	})
	defer SetPackageTypeResolver(nil)

	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	marked := `{"name":"Marked.utm","type":"d","mode":"0755","obj":"kbbbb",` +
		`"attrs":{"x":{"org.liqui.kopiabrowser.packageType":"Y29tLmFwcGxlLnBhY2thZ2U="}}}`

	for _, tc := range []struct {
		name, entry, want string
		graft             bool
	}{
		{"utm", `{"name":"Debian.utm","type":"d","mode":"0755","obj":"kc001"}`, "com.utmapp.utm", false},
		{"upper case", `{"name":"macOS.UTM","type":"d","mode":"0755","obj":"kc002"}`, "com.utmapp.utm", false},
		{"graft", `{"name":"Grafted.utm","type":"d","mode":"0755","obj":"kc003"}`, "com.utmapp.utm", true},
		{"mark wins", marked, "com.apple.package", false},
		{"file", `{"name":"disk.utm","type":"f","mode":"0644","obj":"kc004"}`, "", false},
		{"other ext", `{"name":"photos.d","type":"d","mode":"0755","obj":"kc005"}`, "", false},
		{"no ext", `{"name":"Data","type":"d","mode":"0755","obj":"kc006"}`, "", false},
		{"leading dot", `{"name":".utm","type":"d","mode":"0755","obj":"kc007"}`, "", false},
	} {
		register := s.Register
		if tc.graft {
			register = s.Graft
		}

		id, err := register(RootID, []byte(tc.entry))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		if rec, _ := s.Get(id); rec.PackageType != tc.want {
			t.Errorf("%s: PackageType = %q, want %q", tc.name, rec.PackageType, tc.want)
		}
	}

	if calls["utm"] != 1 {
		t.Errorf("resolver asked about utm %d times, want 1 (cached)", calls["utm"])
	}

	// Removing the resolver doesn't change a record already registered.
	SetPackageTypeResolver(nil)

	id, err := s.Register(RootID, []byte(`{"name":"Debian.utm","type":"d","mode":"0755","obj":"kc001"}`))
	if err != nil {
		t.Fatal(err)
	}

	if rec, _ := s.Get(id); rec.PackageType != "com.utmapp.utm" {
		t.Errorf("re-registered Debian.utm: PackageType = %q, want it kept", rec.PackageType)
	}

	id, err = s.Register(RootID, []byte(`{"name":"Later.utm","type":"d","mode":"0755","obj":"kc008"}`))
	if err != nil {
		t.Fatal(err)
	}

	if rec, _ := s.Get(id); rec.PackageType != "" {
		t.Errorf("without a resolver: PackageType = %q, want \"\"", rec.PackageType)
	}
}

const baseWithMtime =`{"name":"m.txt","type":"f","mode":"0644","mtime":"2026-01-02T03:04:05Z","obj":"kaaaa",` +
	`"attrs":{"x":{"org.liqui.keep":"a2VlcA=="}}}`

// prompts/143: a date set on its own is local metadata. It keeps the Base's
// mode and xattrs, makes the record metadata-modified (not dirty), goes away
// when set back to the Base's date, stays when it changes mid-upload, and
// gives way to a content edit's own date.
func TestSetModTimeIsLocalMetadata(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(baseWithMtime))
	if err != nil {
		t.Fatal(err)
	}

	baseTime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	when := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	if changed, _ := s.SetModTime(id, baseTime); changed {
		t.Error("setting the Base's own date reported a change")
	}

	if changed, err := s.SetModTime(id, when); err != nil || !changed {
		t.Fatalf("SetModTime: changed=%v err=%v", changed, err)
	}

	rec, _ := s.Get(id)
	if !rec.Modified() || rec.Dirty || rec.ContentFile != "" || !rec.EffectiveModTime().Equal(when) {
		t.Fatalf("after touch: modified=%v dirty=%v contentFile=%q mtime=%v", rec.Modified(), rec.Dirty, rec.ContentFile, rec.EffectiveModTime())
	}

	if rec.EffectiveMode() != 0o644 || string(rec.EffectiveXattrs()["org.liqui.keep"]) != "keep" {
		t.Fatalf("after touch: mode=%#o xattrs=%v; want the Base's kept", rec.EffectiveMode(), rec.EffectiveXattrs())
	}

	// Back to the Base's date: clean again.
	if _, err := s.SetModTime(id, baseTime); err != nil {
		t.Fatal(err)
	}

	if rec, _ = s.Get(id); rec.Modified() || !rec.EffectiveModTime().Equal(baseTime) {
		t.Fatalf("set back: modified=%v mtime=%v; want clean at the Base's date", rec.Modified(), rec.EffectiveModTime())
	}

	// Touched again while an upload of the earlier touch runs: the newer
	// date stays for the next commit.
	if _, err := s.SetModTime(id, when); err != nil {
		t.Fatal(err)
	}

	rec, _ = s.Get(id)
	captured := rec.MetaGeneration

	later := when.Add(time.Hour)
	if _, err := s.SetModTime(id, later); err != nil {
		t.Fatal(err)
	}

	uploaded := `{"name":"m.txt","type":"f","mode":"0644","mtime":"2020-01-01T00:00:00Z","obj":"kaaaa","attrs":{"x":{"org.liqui.keep":"a2VlcA=="}}}`
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: json.RawMessage(uploaded)}, nil,
		map[string]uint64{id: captured}, "manifest-2", time.Now()); err != nil {
		t.Fatal(err)
	}

	if rec, _ = s.Get(id); !rec.Modified() || !rec.EffectiveModTime().Equal(later) {
		t.Fatalf("after commit: modified=%v mtime=%v; want still modified at %v", rec.Modified(), rec.EffectiveModTime(), later)
	}

	// Committed with no later change: folded into the Base.
	uploaded = strings.Replace(uploaded, "2020-01-01T00:00:00Z", later.Format(time.RFC3339), 1)

	if err := s.CommitSnapshot(map[string]json.RawMessage{id: json.RawMessage(uploaded)}, nil,
		map[string]uint64{id: rec.MetaGeneration}, "manifest-3", time.Now()); err != nil {
		t.Fatal(err)
	}

	if rec, _ = s.Get(id); rec.Modified() || !rec.MetaModTime.IsZero() || !rec.EffectiveModTime().Equal(later) {
		t.Fatalf("after second commit: modified=%v metaModTime=%v mtime=%v", rec.Modified(), rec.MetaModTime, rec.EffectiveModTime())
	}

	// A content edit carries its own date and drops the touched one.
	if _, err := s.SetModTime(id, when); err != nil {
		t.Fatal(err)
	}

	edited := time.Date(2025, 5, 5, 5, 5, 5, 0, time.UTC)
	if err := s.UpdateContent(id, strings.NewReader("new"), edited); err != nil {
		t.Fatal(err)
	}

	if rec, _ = s.Get(id); !rec.MetaModTime.IsZero() || !rec.EffectiveModTime().Equal(edited) || rec.MetaModified {
		t.Fatalf("after content edit: metaModTime=%v mtime=%v metaModified=%v", rec.MetaModTime, rec.EffectiveModTime(), rec.MetaModified)
	}
}
