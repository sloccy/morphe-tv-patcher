package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestADamagedOrMissingStateFileIsReplacedByItsBackup(t *testing.T) {
	for name, damage := range map[string]func(path string) error{
		"cut short":     func(p string) error { return os.Truncate(p, 20) },
		"empty":         func(p string) error { return os.Truncate(p, 0) },
		"between moves": os.Remove, // a crash after the old file was moved aside
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.AddDevice("Bedroom", "10.0.0.5"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AddDevice("Kitchen", "10.0.0.6"); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "settings.json")
			if err := damage(path); err != nil {
				t.Fatal(err)
			}
			for range 2 { // the second time the repaired file itself is read
				s, err = Open(dir)
				if err != nil {
					t.Fatalf("the server would not start: %v", err)
				}
				if d := s.Settings().Devices; len(d) != 1 || d[0].Name != "Bedroom" {
					t.Fatalf("devices = %+v, want the state from before the last change", d)
				}
			}
		})
	}
}

func TestADamagedFileWithNoBackupIsAnErrorNotAnEmptyStart(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agents.json"), []byte(`{"agents": {`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("started empty: every paired TV would have been forgotten")
	}
}

func TestOnlyOneProcessOwnsTheStateAndAReaderChangesNothing(t *testing.T) {
	dir := t.TempDir()
	owner, err := OpenExclusive(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.AddDevice("Bedroom", "10.0.0.5"); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExclusive(dir, 0); !errors.Is(err, ErrInUse) {
		t.Fatalf("a second owner got %v", err)
	}
	reader, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.AddDevice("Kitchen", "10.0.0.6"); err != nil {
		t.Fatal(err)
	}
	if again, _ := OpenReadOnly(dir); len(again.Settings().Devices) != 1 {
		t.Fatal("a reader wrote to the files of the running server")
	}
	// a server that is restarting lets go within a moment
	time.AfterFunc(150*time.Millisecond, func() { _ = owner.Close() })
	next, err := OpenExclusive(dir, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = next.Close()
}

func TestANewlyPairedTVSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	e, _, err := s.NewEnrollment("Den", "", "10.0.0.9", []string{"arm64-v8a"}, 34, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApproveEnrollment(e.ID, e.Code, "", "", now); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(dir); err != nil || len(s.Settings().Devices) != 1 || s.Settings().Devices[0].Name != "Den" {
		t.Fatalf("%v %+v", err, s.Settings().Devices)
	}
	// what an earlier version left behind: the TV has its token, the settings do not know it
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if s, err = Open(dir); err != nil || len(s.Settings().Devices) != 1 || s.Settings().Devices[0].ID != "den" {
			t.Fatalf("%v %+v", err, s.Settings().Devices)
		}
	}
}
