package agentapi

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sloccy/morphe-tv-patcher/internal/apk"
	"github.com/sloccy/morphe-tv-patcher/internal/apk/apktest"
)

// The app on the TV works out what is installed with its own copy of apk.ContentID
// (tvagent/src/.../ContentId.java). If the two ever disagree every app looks different and is
// reinstalled at every check, so this runs the Java one on an APK made here and compares.
func TestTheAppsContentIDMatchesTheServers(t *testing.T) {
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
	src, err := os.ReadFile("../../tvagent/src/com/sloccy/tvagent/ContentId.java")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	java := regexp.MustCompile(`(?m)^package .*\n`).ReplaceAllString(string(src), "")
	if err := os.WriteFile(filepath.Join(dir, "ContentId.java"), []byte(java), 0o600); err != nil { //nolint:gosec // a temp dir
		t.Fatal(err)
	}
	main := `import java.io.File; public class Main { public static void main(String[] a) throws Exception { System.out.println(ContentId.of(new File(a[0]), a[1])); } }`
	if err := os.WriteFile(filepath.Join(dir, "Main.java"), []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}

	cert, _ := apktest.Cert("parity")
	file := filepath.Join(dir, "t.apk")
	body := apktest.SignedAPK(map[string][]byte{
		"AndroidManifest.xml":   []byte("manifest"),
		"classes.dex":           []byte("dex one"),
		"lib/arm64-v8a/libé.so": []byte("native"), // a name that is not ASCII sorts by its UTF-8 bytes
		"res/raw/z.bin":         make([]byte, 5000),
		"META-INF/services/x":   []byte("svc"),
	}, cert)
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(file) //nolint:gosec // a file made a moment ago in a temp dir
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	st, _ := f.Stat()
	signer, err := apk.SignerSHA256(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	want, err := apk.ContentID(file)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), javaBin, "-Dfile.encoding=UTF-8", "Main.java", file, signer) //nolint:gosec // our own test program
	cmd.Dir = dir
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("java: %v\n%s", err, got)
	}
	if strings.TrimSpace(string(got)) != want {
		t.Fatalf("the app computes %q, the server %q", strings.TrimSpace(string(got)), want)
	}
}

// CI points TVAGENT_APK at the built app to check it is what the image should carry.
func TestTheBuiltAPKIsTheAgent(t *testing.T) {
	path := os.Getenv("TVAGENT_APK")
	if path == "" {
		t.Skip("TVAGENT_APK is not set")
	}
	m, err := apk.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if m.Package != "com.sloccy.tvagent" || m.VersionCode == 0 || !m.Leanback {
		t.Fatalf("manifest = %+v", m)
	}
	for _, p := range []string{"android.permission.INTERNET", "android.permission.REQUEST_INSTALL_PACKAGES", "android.permission.RECEIVE_BOOT_COMPLETED"} {
		found := false
		for _, have := range m.Permissions {
			found = found || have == p
		}
		if !found {
			t.Errorf("missing permission %s in %v", p, m.Permissions)
		}
	}
}

// The app decides whether an installed version is the wanted one with Versions.java: the patched
// APK's own name and code when the server sends them, else the patches' label.
func TestTheAppComparesTheAPKsOwnVersion(t *testing.T) {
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
	src, err := os.ReadFile("../../tvagent/src/com/sloccy/tvagent/Versions.java")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	java := regexp.MustCompile(`(?m)^package .*\n`).ReplaceAllString(string(src), "")
	if err := os.WriteFile(filepath.Join(dir, "Versions.java"), []byte(java), 0o600); err != nil { //nolint:gosec // a temp dir
		t.Fatal(err)
	}
	main := `public class Main { public static void main(String[] a) {
		System.out.println(Versions.same(a[0], Long.parseLong(a[1]), a[2], Long.parseLong(a[3]), a[4]) + " " + Versions.shown(a[0], Long.parseLong(a[1]), a[2], Long.parseLong(a[3]), a[4])); } }`
	if err := os.WriteFile(filepath.Join(dir, "Main.java"), []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	label := "13.2.2 build 27250"
	for _, c := range []struct {
		have, haveCode, wantName, wantCode, want string
	}{
		{"13.2.2", "27250", "13.2.2", "27250", "true " + label}, // the build the patches name
		{"13.2.2", "27249", "13.2.2", "27250", "false 13.2.2"},  // the other build of the same version
		{"13.2.1", "27250", "13.2.2", "27250", "false 13.2.1"},  // another version
		{"13.2.2", "27250", "13.2.2", "0", "true " + label},     // a code the server did not know
		{"13.2.2", "27250", "", "0", "false 13.2.2"},            // an older server: the label is all there is
		{"13.2.2 build 27250", "1", "", "0", "true " + label},   // ...and an app that spells it out
	} {
		cmd := exec.CommandContext(context.Background(), javaBin, "Main.java", c.have, c.haveCode, c.wantName, c.wantCode, label) //nolint:gosec // our own test program
		cmd.Dir = dir
		got, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("java: %v\n%s", err, got)
		}
		if strings.TrimSpace(string(got)) != c.want {
			t.Errorf("%+v: got %q", c, strings.TrimSpace(string(got)))
		}
	}
}
