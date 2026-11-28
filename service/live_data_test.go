package service

import (
	"testing"
	"time"

	"github.com/swimresults/import-service/importer"
	"github.com/swimresults/import-service/model"
)

type liveCall struct{ meeting, source string }

// fakeLiveData records sends synchronously and controls the clock.
func fakeLiveData(t *testing.T) (*[]liveCall, *time.Time) {
	t.Helper()
	calls := &[]liveCall{}
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	send, clock, run := liveDataSend, liveDataNow, liveDataGo
	liveDataSend = func(m, s string) error { *calls = append(*calls, liveCall{m, s}); return nil }
	liveDataNow = func() time.Time { return now }
	liveDataGo = func(f func()) { f() }
	liveDataMu.Lock()
	liveDataLast = map[string]time.Time{}
	liveDataMu.Unlock()
	t.Cleanup(func() { liveDataSend, liveDataNow, liveDataGo = send, clock, run })
	return calls, &now
}

func TestRecordLiveDataThrottle(t *testing.T) {
	calls, now := fakeLiveData(t)

	recordLiveData("M", LiveSourceEasyWk)
	recordLiveData("M", LiveSourceEasyWk)
	*now = now.Add(liveDataThrottle - time.Millisecond)
	recordLiveData("M", LiveSourceEasyWk)
	if len(*calls) != 1 {
		t.Fatalf("within throttle: %d calls, want 1", len(*calls))
	}

	recordLiveData("OTHER", LiveSourceAlge)
	if len(*calls) != 2 || (*calls)[1] != (liveCall{"OTHER", "alge"}) {
		t.Errorf("other meeting: %v", *calls)
	}

	*now = now.Add(time.Millisecond)
	recordLiveData("M", LiveSourceEasyWk)
	if len(*calls) != 3 {
		t.Errorf("after throttle: %d calls, want 3", len(*calls))
	}

	recordLiveData("", LiveSourceEasyWk)
	if len(*calls) != 3 {
		t.Error("empty meeting must not be sent")
	}
}

func setLiveMeeting(t *testing.T, meeting, password string) {
	t.Helper()
	prev := importer.CurrentMeeting
	importer.CurrentMeeting = model.EasyWkMeeting{Meeting: meeting, Password: password}
	t.Cleanup(func() { importer.CurrentMeeting = prev })
}

func TestTimingRequestsRecordLiveData(t *testing.T) {
	setLiveMeeting(t, "IESC26", "geheim")
	for _, tc := range []struct {
		name string
		call func() (string, error)
		want liveCall
	}{
		{"easywk ping", func() (string, error) {
			return EasyWkLivetimingRequest(model.EasyWkActionRequest{Password: "geheim", Action: "ping"})
		}, liveCall{"IESC26", "easywk"}},
		{"easywk v2 ping", func() (string, error) {
			return EasyWkLivetimingRequestV2([]model.EasyWkAction{{Key: "pwd", Value: "geheim"}, {Key: "action", Value: "ping"}})
		}, liveCall{"IESC26", "easywk-v2"}},
		{"easywk v3 text", func() (string, error) {
			return EasyWkLivetimingRequestV3(model.EasyWkActionRequest{Password: "geheim", Action: "text"})
		}, liveCall{"IESC26", "easywk-v3"}},
		{"easywk unknown action still counts as data", func() (string, error) {
			return EasyWkLivetimingRequest(model.EasyWkActionRequest{Password: "geheim", Action: "foo"})
		}, liveCall{"IESC26", "easywk"}},
		{"alge with password", func() (string, error) {
			return AlgeLivetimingRequestWithPassword(model.AlgeActionRequest{Password: "geheim", Action: "PING"})
		}, liveCall{"IESC26", "alge"}},
		{"alge with auth", func() (string, error) {
			return AlgeLivetimingRequest("OTHER26", model.AlgeActionRequest{Action: "PING"})
		}, liveCall{"OTHER26", "alge"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, _ := fakeLiveData(t)
			if _, err := tc.call(); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 || (*calls)[0] != tc.want {
				t.Errorf("calls = %v, want [%v]", *calls, tc.want)
			}
		})
	}
}

func TestTimingRequestsWithoutMeetingDontRecord(t *testing.T) {
	calls, _ := fakeLiveData(t)

	setLiveMeeting(t, "IESC26", "geheim")
	_, _ = EasyWkLivetimingRequest(model.EasyWkActionRequest{Password: "falsch", Action: "ping"})
	_, _ = AlgeLivetimingRequestWithPassword(model.AlgeActionRequest{Password: "falsch", Action: "PING"})
	_, _ = EasyWkLivetimingRequest(model.EasyWkActionRequest{Password: "geheim"}) // no action

	setLiveMeeting(t, "", "geheim")
	if _, err := EasyWkLivetimingRequest(model.EasyWkActionRequest{Password: "geheim", Action: "ping"}); err == nil {
		t.Error("unresolved meeting: want error")
	}
	_, _ = AlgeLivetimingRequestWithPassword(model.AlgeActionRequest{Password: "geheim", Action: "PING"})

	if len(*calls) != 0 {
		t.Errorf("calls = %v, want none", *calls)
	}
}
