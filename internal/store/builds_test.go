package store

import (
	"os"
	"path/filepath"
	"testing"
)

// Records saved as "builds" could hold the CPUs of one downloaded file, so they must not be trusted.
func TestBuildRecordsFromOlderVersionsAreLearnedAgain(t *testing.T) {
	dir := t.TempDir()
	old := `{"apps":{"com.x":{"signer_sha256":"aa","builds":{"1.0":["arm64-v8a"]}}},"installs":{}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, known := st.Builds("com.x", "1.0"); known {
		t.Fatalf("old record was trusted: %v", b)
	}
	if st.App("com.x").SignerSHA256 != "aa" {
		t.Error("the rest of the app's state must survive")
	}
	if err := st.SetBuilds("com.x", "1.0", []string{"arm64-v8a", "armeabi-v7a"}); err != nil {
		t.Fatal(err)
	}
	if st, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	if b, known := st.Builds("com.x", "1.0"); !known || len(b) != 2 {
		t.Fatalf("a record from a release page must persist: %v", b)
	}
}
