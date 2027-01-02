package agentapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// runJava runs main with classes of the TV app beside it, and returns what it printed.
func runJava(t *testing.T, classes []string, main string, args ...string) (string, error) {
	t.Helper()
	javaBin, err := exec.LookPath("java")
	if err != nil {
		t.Skip("no java")
	}
	out, _ := exec.CommandContext(context.Background(), javaBin, "--version").CombinedOutput() //nolint:gosec // java found on PATH, for a test
	major := 0
	if m := regexp.MustCompile(`\b(\d+)[.\s]`).FindStringSubmatch(string(out)); len(m) == 2 {
		major, _ = strconv.Atoi(m[1])
	}
	if major < 22 {
		t.Skip("running several source files needs Java 22 or newer")
	}
	dir := t.TempDir()
	files := map[string]string{"Main.java": main}
	for _, c := range classes {
		src, err := os.ReadFile("../../tvagent/src/com/sloccy/tvagent/" + c + ".java") //nolint:gosec // a source file of ours
		if err != nil {
			t.Fatal(err)
		}
		files[c+".java"] = regexp.MustCompile(`(?m)^package .*\n`).ReplaceAllString(string(src), "")
	}
	for n, s := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(context.Background(), javaBin, append([]string{"Main.java"}, args...)...) //nolint:gosec // our own test program
	cmd.Dir = dir
	got, err := cmd.Output() // not the compiler's warnings, which go to the other stream
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		err = fmt.Errorf("%w: %s", err, ee.Stderr)
	}
	return string(got), err
}

// flaky cuts a response off after a number of bytes, as a dropped connection does.
type flaky struct {
	http.ResponseWriter
	left int
}

func (f *flaky) Write(b []byte) (int, error) {
	if len(b) >= f.left {
		_, _ = f.ResponseWriter.Write(b[:f.left])
		if fl, ok := f.ResponseWriter.(http.Flusher); ok {
			fl.Flush()
		}
		panic(http.ErrAbortHandler)
	}
	f.left -= len(b)
	return f.ResponseWriter.Write(b)
}

// The TV's own download code against the server's own file serving, over a connection that breaks.
func TestTheAppsDownloadGoesOnWhereItWasCutOff(t *testing.T) {
	body := make([]byte, 3<<20)
	r := rand.NewChaCha8([32]byte{1})
	_, _ = r.Read(body)
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	file := filepath.Join(t.TempDir(), "app.apk")
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var ranges []string
	cuts := 0 // how many more requests break after about a megabyte
	status := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		cut, code := cuts > 0, status
		cuts--
		mu.Unlock()
		switch {
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(http.StatusUnauthorized)
		case code == http.StatusServiceUnavailable:
			w.Header().Set("Retry-After", "300")
			w.Header().Set("X-Tv-Patcher-Building", "1")
			fail(w, code, "the server is building this app again")
		case code == 1503: // a proxy in front of the server
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
		case code != 0:
			w.WriteHeader(code)
		case cut:
			serveFile(&flaky{w, 1 << 20}, r, file, "app.apk")
		default:
			serveFile(w, r, file, "app.apk")
		}
	}))
	defer srv.Close()

	const main = `import java.io.File;
public class Main { public static void main(String[] a) throws Exception {
	File f = new File(a[1]);
	try { Download.fetch(s -> {}, a[0], "tok", f, a[2], Integer.parseInt(a[3]), 1); System.out.println("done " + f.length() + " " + Download.part(f).exists()); }
	catch (Exception e) { System.out.println("failed " + Download.part(f).length() + " " + e.getClass().getSimpleName() + " " + e.getMessage()); }
} }`
	dest := filepath.Join(t.TempDir(), "got.apk")
	get := func(sha string, attempts, breaks, code int) string {
		t.Helper()
		mu.Lock()
		ranges, cuts, status = nil, breaks, code
		mu.Unlock()
		out, err := runJava(t, []string{"Download"}, main, srv.URL, dest, sha, strconv.Itoa(attempts))
		if err != nil {
			t.Fatalf("java: %v\n%s", err, out)
		}
		return strings.TrimSpace(out)
	}
	done := fmt.Sprintf("done %d false", len(body))

	if got := get(sha, 4, 2, 0); got != done || len(ranges) != 3 || ranges[0] != "" || !strings.HasPrefix(ranges[2], "bytes=") {
		t.Fatalf("two interruptions: %s %q", got, ranges)
	}
	if b, _ := os.ReadFile(dest); sha256.Sum256(b) != sum { //nolint:gosec // our temp file
		t.Fatal("the pieces do not make the file")
	}

	// given up on in one check, gone on with in the next
	_ = os.Remove(dest)
	if got := get(sha, 1, 9, 0); !strings.HasPrefix(got, "failed ") || strings.HasPrefix(got, "failed 0 ") {
		t.Fatalf("one attempt: %s", got)
	}
	if got := get(sha, 1, 0, 0); got != done || len(ranges) != 1 || ranges[0] == "" {
		t.Fatalf("the next check: %s %q", got, ranges)
	}

	// a kept piece that is not part of this file is thrown away, once
	_ = os.Remove(dest)
	if err := os.WriteFile(dest+".part", make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := get(sha, 1, 0, 0); got != done || len(ranges) != 2 || ranges[1] != "" {
		t.Fatalf("a bad piece: %s %q", got, ranges)
	}
	// as is one that is longer than the file
	_ = os.Remove(dest)
	_ = os.WriteFile(dest+".part", make([]byte, len(body)+5), 0o600)
	if got := get(sha, 1, 0, 0); got != done {
		t.Fatalf("a piece that is too long: %s", got)
	}

	// a file that is simply the wrong one is refused and not kept
	_ = os.Remove(dest)
	if got := get(strings.Repeat("0", 64), 4, 0, 0); !strings.HasPrefix(got, "failed 0 Refused the download is corrupt") || len(ranges) != 1 {
		t.Fatalf("a wrong checksum: %s %q", got, ranges)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a file with the wrong checksum was given its name")
	}
	if kindOf(get(strings.Repeat("0", 64), 1, 0, 0)) != "wrong-file" {
		t.Fatal("the server does not recognise the app's words for a wrong checksum")
	}
	if got := get(sha, 4, 0, 503); got != "failed 0 Later the server is building this app again" || len(ranges) != 1 {
		t.Fatalf("a file that is not ready: %s %q", got, ranges)
	}
	if got := get(sha, 2, 0, 1503); !strings.Contains(got, "HTTP 503") || strings.Contains(got, "Later") || len(ranges) != 2 {
		t.Fatalf("a proxy's 503 is a failure to try again, not the server building: %s %q", got, ranges)
	}
	if got := get(sha, 4, 0, 404); !strings.Contains(got, "Refused download refused: HTTP 404") || len(ranges) != 1 {
		t.Fatalf("404: %s %q", got, ranges)
	}
	if got := get(sha, 3, 0, 502); len(ranges) != 3 || kindOf(got) != "download" {
		t.Fatalf("502 is worth another try: %s %q", got, ranges)
	}
}

func TestAClockThatWasWrongDoesNotHoldUpdatesBack(t *testing.T) {
	out, err := runJava(t, []string{"Clock"}, `public class Main { public static void main(String[] a) {
		System.out.println(Clock.elapsed(100, 350) + " " + (Clock.elapsed(5000, 350) > 365L * 86400000)); } }`)
	if err != nil || strings.TrimSpace(out) != "250 true" {
		t.Fatalf("%v %s", err, out)
	}
}

// Two apps on weak Wi-Fi: the piece of one must survive the download of the other.
func TestKeptPiecesOfOtherAppsSurvive(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"aa.apk.part", "bb.apk.part", "cc.apk", "dd.apk", "dd.apk.part", "other.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runJava(t, []string{"Download"}, `import java.io.File; import java.util.*;
public class Main { public static void main(String[] a) {
	TreeSet<String> names = new TreeSet<>();
	for (File f : Download.leftovers(new File(a[0]), new HashSet<>(Arrays.asList("aa", "bb", "cc")))) names.add(f.getName());
	System.out.println(names); } }`, dir)
	if err != nil || strings.TrimSpace(out) != "[dd.apk, dd.apk.part]" {
		t.Fatalf("%v %s", err, out)
	}
}
