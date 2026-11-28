package service

// Every timing request (EasyWK, ALGE, including pings) tells start-service that live data arrived, so the apps
// can show when the timing system last sent anything. Calls run in the background so timing responses aren't
// slowed, and are throttled per meeting.

import (
	"fmt"
	"sync"
	"time"

	"github.com/swimresults/import-service/importer"
)

const liveDataThrottle = 10 * time.Second

const (
	LiveSourceEasyWk   = "easywk"
	LiveSourceEasyWkV2 = "easywk-v2"
	LiveSourceEasyWkV3 = "easywk-v3"
	LiveSourceAlge     = "alge"
)

var (
	liveDataMu   sync.Mutex
	liveDataLast = map[string]time.Time{}

	// replaced in tests
	liveDataSend = importer.RecordLiveData
	liveDataNow  = time.Now
	liveDataGo   = func(f func()) { go f() }
)

// recordLiveData reports received timing data for the meeting, at most once per liveDataThrottle.
func recordLiveData(meeting string, source string) {
	if meeting == "" {
		return
	}
	now := liveDataNow()
	liveDataMu.Lock()
	if last, ok := liveDataLast[meeting]; ok && now.Sub(last) < liveDataThrottle {
		liveDataMu.Unlock()
		return
	}
	liveDataLast[meeting] = now
	liveDataMu.Unlock()

	liveDataGo(func() {
		if err := liveDataSend(meeting, source); err != nil {
			fmt.Printf("[live data] %s (%s): %v\n", meeting, source, err)
		}
	})
}
