package runner

import (
	"testing"

	"github.com/sloccy/morphe-tv-patcher/internal/apkmirror"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

func TestGetURLPointsAsCloseToTheFileAsIsKnown(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: st}
	if got := r.getURL("tv.unknown", "1.0", ""); got != apkmirror.BaseURL+"/?post_type=app_release&searchtype=apk&s=tv.unknown" {
		t.Error(got)
	}
	if got := r.getURL("com.tubitv", "1.0", ""); got != apkmirror.BaseURL+"/uploads/?appcategory=tubi-free-movies-live-tv-android-tv" {
		t.Error(got)
	}
	if err := st.SetReleaseURL("com.tubitv", "1.0", "https://www.apkmirror.com/apk/t/x-release/"); err != nil {
		t.Fatal(err)
	}
	if got := r.getURL("com.tubitv", "1.0", ""); got != "https://www.apkmirror.com/apk/t/x-release/" {
		t.Error(got)
	}
}
