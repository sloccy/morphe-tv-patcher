package store

import (
	"strconv"
	"testing"
	"time"
)

func TestRemoteEnrollmentsDoNotUseUpTheLANsPlaces(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range maxRemoteEnrollments {
		if _, _, err := s.NewRemoteEnrollment(strconv.Itoa(i), "", "internet", nil, 34, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.NewRemoteEnrollment("extra", "", "internet", nil, 34, now); err == nil {
		t.Fatal("over the remote cap")
	}
	if _, _, err := s.NewRemoteEnrollment("0", "", "internet", nil, 34, now); err != nil {
		t.Fatalf("a TV asking again replaces its own request: %v", err)
	}
	for i := range maxEnrollments {
		if _, _, err := s.NewEnrollment(strconv.Itoa(i), "", "192.168.1.9", nil, 34, now); err != nil {
			t.Fatalf("LAN place %d: %v", i, err)
		}
	}
}

func TestRemoteEnrollmentsHaveAnHourlyLimit(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ask := func(at time.Time) error {
		_, _, err := s.NewRemoteEnrollment("same", "", "internet", nil, 34, at)
		return err
	}
	for i := range maxRemotePerHour {
		if err := ask(now); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if ask(now) == nil {
		t.Fatal("over the hourly limit")
	}
	s.DismissRemoteEnrollments()
	if err := ask(now); err != nil {
		t.Fatalf("after dismiss all: %v", err)
	}
	if err := ask(now.Add(2 * time.Hour)); err != nil {
		t.Fatalf("an hour later: %v", err)
	}
}

func TestInternetDevicesAreNeverMatchedToAnAskingTV(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, host := range []string{"internet", "172.18.0.2"} {
		e, _, err := s.NewRemoteEnrollment("Living room", "", host, nil, 0, now)
		if err != nil {
			t.Fatal(err)
		}
		if dev, err := s.ApproveEnrollment(e.ID, e.Code, "", "", now); err != nil || dev.Host != "" {
			t.Fatalf("%+v %v", dev, err)
		}
	}
	if id := s.DeviceForTV("192.168.1.50", "Living room"); id != "" {
		t.Errorf("a LAN TV with the same name was matched to %q", id)
	}
	again, err := Open(dir)
	if err != nil || len(again.Settings().Devices) != 2 {
		t.Errorf("the devices were not saved: %v", err)
	}
}
