package session

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// prompts/182: a UTM bundle an app wrote on a real disk reaches the
// snapshot as a plain directory, with no package mark. Once the extension's
// type lookup says its extension is a package, a fresh mount reports it as
// one package item: it lists nothing, EvictHierarchy offers it as a single
// candidate (so its root goes dataless), and it materializes whole.
func TestPackageByExtensionAfterRemount(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	// Written as an ordinary folder: no resolver, no mark.
	vms := createDir(t, m, handle, "root", "virtual-machines")
	notes := createFile(t, m, handle, vms.ID, "notes.txt", "notes\n")
	vm := createDir(t, m, handle, vms.ID, "Debian.utm")
	createFile(t, m, handle, vm.ID, "config.plist", "<plist/>\n")
	data := createDir(t, m, handle, vm.ID, "Data")
	createFile(t, m, handle, data.ID, "disk.qcow2", "disk image\n")

	if vm.PackageType != "" {
		t.Fatalf("created as a folder, yet packageType = %q", vm.PackageType)
	}

	if id := forceSnapshot(t, m, handle); id == "" {
		t.Fatal("snapshot did not complete")
	}

	store.SetPackageTypeResolver(func(ext string) string {
		if ext == "utm" {
			return "com.utmapp.utm"
		}

		return ""
	})
	defer store.SetPackageTypeResolver(nil)

	m2 := NewManager()
	res := call(t, m2, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": s.source, "stateDir": t.TempDir(),
		},
	})

	var opened struct {
		Handle uint64 `json:"handle"`
	}

	if err := json.Unmarshal(res, &opened); err != nil {
		t.Fatal(err)
	}

	h2 := opened.Handle

	folder, ok := enumerate(t, m2, h2, store.RootID)["virtual-machines"]
	if !ok {
		t.Fatal("virtual-machines missing after the remount")
	}

	kids := enumerate(t, m2, h2, folder.ID)

	pkg, ok := kids["Debian.utm"]
	if !ok {
		t.Fatalf("Debian.utm missing after the remount: %v", kids)
	}

	if pkg.PackageType != "com.utmapp.utm" {
		t.Fatalf("Debian.utm packageType = %q, want com.utmapp.utm", pkg.PackageType)
	}

	if inside := enumerate(t, m2, h2, pkg.ID); len(inside) != 0 {
		t.Errorf("the package lists its members: %v", inside)
	}

	got := hierarchyEvictable(t, m2, h2, folder.ID)
	notes2 := kids["notes.txt"]

	if len(got.Candidates) != 2 || !containsID(got.Candidates, pkg.ID) || !containsID(got.Candidates, notes2.ID) {
		t.Errorf("candidates = %v, want exactly the package %s and notes.txt %s (was %s)", got.Candidates, pkg.ID, notes2.ID, notes.ID)
	}

	sameTree(t, readTree(t, materializeTo(t, m2, h2, pkg.ID)), map[string]string{
		"config.plist":    "<plist/>\n",
		"Data/disk.qcow2": "disk image\n",
	})
}
