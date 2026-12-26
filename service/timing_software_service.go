package service

import (
	"errors"
	"fmt"
	"github.com/swimresults/import-service/importer"
	"github.com/swimresults/import-service/model"
	"github.com/swimresults/service-core/misc"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type meetingRaceState struct {
	event int
	heat  int
}

var (
	meetingRaceStatesMu sync.RWMutex
	meetingRaceStates   = make(map[string]meetingRaceState)

	lastStartedHeat = importer.LastStartedHeat // replaced in tests
)

// maxRestoredHeatAge: times are never added to a heat that started longer ago than this, e.g. on the day before
const maxRestoredHeatAge = time.Hour

func setCurrentHeatEvent(meeting string, event int, heat int) {
	meetingRaceStatesMu.Lock()
	defer meetingRaceStatesMu.Unlock()

	meetingRaceStates[meeting] = meetingRaceState{
		event: event,
		heat:  heat,
	}
}

// getCurrentHeatEvent returns the event and heat the timing system started last, 0 and 0 if there is none. After a restart
// of this service it isn't known here, so the heat that was started last is read from start-service.
func getCurrentHeatEvent(meeting string) (int, int) {
	meetingRaceStatesMu.RLock()
	state, ok := meetingRaceStates[meeting]
	meetingRaceStatesMu.RUnlock()
	if ok {
		return state.event, state.heat
	}

	event, heat, startedAt, err := lastStartedHeat(meeting)
	if err != nil {
		fmt.Printf("[live timing] current heat of %s unknown: %v\n", meeting, err)
		return 0, 0
	}
	if event == 0 || heat == 0 || time.Since(startedAt).Abs() > maxRestoredHeatAge {
		return 0, 0
	}

	meetingRaceStatesMu.Lock()
	defer meetingRaceStatesMu.Unlock()
	if state, ok := meetingRaceStates[meeting]; ok { // the next heat started in the meantime
		return state.event, state.heat
	}
	meetingRaceStates[meeting] = meetingRaceState{event: event, heat: heat}
	fmt.Printf("[live timing] continue with event %d, heat %d of %s\n", event, heat, meeting)
	return event, heat
}

func EasyWkLivetimingRequestV2(requests []model.EasyWkAction) (string, error) {
	request := model.EasyWkActionRequest{}
	for _, r := range requests {
		switch r.Key {
		case "pwd":
			request.Password = r.Value
			break
		case "action":
			request.Action = r.Value
			break
		case "keepsum":
			request.KeepSum = r.Value
			break
		case "firstlane":
			request.FirstLane, _ = strconv.Atoi(r.Value)
			break
		case "lanecount":
			request.LaneCount, _ = strconv.Atoi(r.Value)
			break
		case "event":
			request.Event, _ = strconv.Atoi(r.Value)
			break
		case "heat":
			request.Heat, _ = strconv.Atoi(r.Value)
			break
		case "maxheat":
			request.MaxHeat, _ = strconv.Atoi(r.Value)
			break
		case "lane":
			request.Lane, _ = strconv.Atoi(r.Value)
			break
		case "meter":
			request.Meter = r.Value
			break
		case "time":
			request.Time, _ = strconv.Atoi(r.Value)
			break
		case "finished":
			request.Finished = r.Value
			break
		case "content":
			request.Content = r.Value
			break
		}
	}

	return easyWkLivetimingRequest(request, LiveSourceEasyWkV2)
}

// EasyWkLivetimingRequest handles EasyWK v1 requests (form/query encoded).
func EasyWkLivetimingRequest(request model.EasyWkActionRequest) (string, error) {
	return easyWkLivetimingRequest(request, LiveSourceEasyWk)
}

// EasyWkLivetimingRequestV3 handles EasyWK v3 requests (JSON).
func EasyWkLivetimingRequestV3(request model.EasyWkActionRequest) (string, error) {
	return easyWkLivetimingRequest(request, LiveSourceEasyWkV3)
}

func easyWkLivetimingRequest(request model.EasyWkActionRequest, source string) (string, error) {
	pwd := regexp.MustCompile(`[^a-zA-Z0-9 ]+`).ReplaceAllString(request.Password, "")
	pwdIntern := regexp.MustCompile(`[^a-zA-Z0-9 ]+`).ReplaceAllString(importer.CurrentMeeting.Password, "")
	if pwd != pwdIntern || request.Action == "" {
		fmt.Printf("password or no action error with action '%s'\n", request.Action)
		return "ERROR: Passwort nicht korrekt oder keine Aktion definiert", nil
	}

	meeting := importer.GetCurrentEasyWkMeetingId()

	if meeting == "" {
		return "ERROR", errors.New("no meeting for live services declared")
	}

	recordLiveData(meeting, source)

	var err error

	switch request.Action {
	case "ping", "clearsum", "init", "disq", "text":
		return "OK", nil
	case "newrace", "ready":
		// store current event and heat for later timings import
		setCurrentHeatEvent(meeting, request.Event, request.Heat)
		currentEvent, currentHeat := getCurrentHeatEvent(meeting)

		// start heat by setting start time
		err = importer.SetHeatStartTime(meeting, currentEvent, currentHeat)

		return "OK", err
	case "time":
		// import result time
		currentEvent, currentHeat := getCurrentHeatEvent(meeting)
		if currentEvent == 0 || currentHeat == 0 {
			return "OK", fmt.Errorf("[EasyWk Time Import] no event or heat set, skipping import")
		}

		if request.Meter == "" {
			return "OK", fmt.Errorf("[EasyWk Time Import] meter not set for E: %d, H: %d, L: %d", currentEvent, currentHeat, request.Lane)
		}

		reaction := false
		m := 0

		if request.Meter == "RT" {
			reaction = true
		} else {
			mStr := strings.ReplaceAll(request.Meter, "m", "")
			mStr = strings.Trim(mStr, " ")
			m, err = strconv.Atoi(mStr)
			if err != nil {
				return "OK", fmt.Errorf("[EasyWk Time Import] meter to int conversion failed for: %s", mStr)
			}
		}

		var t time.Duration
		var err2 error

		if request.Meter == "RT" {
			t, err2 = EasyWkReactionToDuration(request.Time)
		} else {
			t, err2 = EasyWkTimeToDuration(request.Time)
		}

		if err2 != nil {
			return "OK", fmt.Errorf("[EasyWk Time Import] time to duration conversion failed for: %d", request.Time)
		}

		err = importer.ImportResult(meeting, currentEvent, currentHeat, request.Lane, t, m, reaction, request.Finished == "yes")

		return "OK", err
	case "raceresult":
		currentEvent, currentHeat := getCurrentHeatEvent(meeting)
		if currentEvent == 0 || currentHeat == 0 {
			fmt.Println("[live timing] no event or heat set, there is no heat to finish")
			return "OK", nil
		}
		// set heat to finished
		err = importer.SetHeatFinishTime(meeting, currentEvent, currentHeat)
		return "OK", err
	default:
		return "ERROR: Unbekannte Aktion", nil
	}
}

func EasyWkTimeToDuration(t int) (time.Duration, error) {
	tStr := fmt.Sprintf("%08d", t)
	h, _ := strconv.Atoi(tStr[6:8])
	fmt.Println(
		tStr[0:2] + "h" +
			tStr[2:4] + "m" +
			tStr[4:6] + "s" +
			fmt.Sprintf("%03d", h*10) + "ms")
	d, err := time.ParseDuration(
		tStr[0:2] + "h" +
			tStr[2:4] + "m" +
			tStr[4:6] + "s" +
			fmt.Sprintf("%03d", h*10) + "ms")
	return d, err
}

func EasyWkReactionToDuration(t int) (time.Duration, error) {
	tStr := fmt.Sprintf("%03d", t)
	h, _ := strconv.Atoi(tStr[1:3])
	fmt.Println(
		tStr[0:1] + "s" +
			fmt.Sprintf("%03d", h*10) + "ms")
	d, err := time.ParseDuration(
		tStr[0:1] + "s" +
			fmt.Sprintf("%03d", h*10) + "ms")
	return d, err
}

func AlgeLivetimingRequestWithPassword(request model.AlgeActionRequest) (string, error) {
	pwd := regexp.MustCompile(`[^a-zA-Z0-9 ]+`).ReplaceAllString(request.Password, "")
	pwdIntern := regexp.MustCompile(`[^a-zA-Z0-9 ]+`).ReplaceAllString(importer.CurrentMeeting.Password, "")
	if pwd != pwdIntern || request.Action == "" {
		fmt.Printf("password or no action error with action '%s'\n", request.Action)
		return "ERROR: Passwort nicht korrekt oder keine Aktion definiert", nil
	}

	meeting := importer.GetCurrentEasyWkMeetingId()

	if meeting == "" {
		return "ERROR", fmt.Errorf("%w: no meeting for live services declared", ErrLiveTimingRefused)
	}

	return AlgeLivetimingRequest(meeting, request)
}

// ErrLiveTimingRefused is returned if a request can't be imported, however often it is sent again
var ErrLiveTimingRefused = errors.New("not possible")

// maxDirectAge: up to this age an action counts as just happened
const maxDirectAge = 2 * time.Second

// AlgeLivetimingRequest handles the actions of the timing system that the manager app sends. "time" and "STOP" belong to
// the given event and heat. Older app versions don't send them, then it's the heat that was started last.
func AlgeLivetimingRequest(meeting string, request model.AlgeActionRequest) (string, error) {
	recordLiveData(meeting, LiveSourceAlge)

	event, heat := request.Event, request.Heat
	if (event == 0 || heat == 0) && (request.Action == "time" || request.Action == "STOP") {
		event, heat = getCurrentHeatEvent(meeting)
	}
	age := max(time.Duration(request.Age)*time.Millisecond, 0)

	switch request.Action {
	case "PING":
		return "OK", nil
	case "START":
		// store current event and heat for later timings import
		setCurrentHeatEvent(meeting, event, heat)
		if age > maxDirectAge {
			return "OK", liveTimingError(importer.SetHeatStartTimeAt(meeting, event, heat, misc.TimeNow().Add(-age)))
		}
		return "OK", liveTimingError(importer.SetHeatStartTime(meeting, event, heat))
	case "time":
		if event == 0 || heat == 0 {
			return "OK", fmt.Errorf("%w: no event or heat set, skipping import", ErrLiveTimingRefused)
		}
		if request.Meter == 0 {
			return "OK", fmt.Errorf("%w: meter not set for E: %d, H: %d, L: %d", ErrLiveTimingRefused, event, heat, request.Lane)
		}
		if request.Time <= 0 {
			return "OK", fmt.Errorf("%w: invalid time %d", ErrLiveTimingRefused, request.Time)
		}
		return "OK", liveTimingError(importer.ImportResult(meeting, event, heat, request.Lane, AlgeTimeToDuration(request.Time), request.Meter, false, request.Finished == "yes"))
	case "STOP":
		if event == 0 || heat == 0 {
			fmt.Println("[live timing] no event or heat set, there is no heat to finish")
			return "OK", nil
		}
		return "OK", liveTimingError(importer.SetHeatTime(meeting, event, heat, time.Time{}, misc.TimeNow().Add(-age)))
	default:
		return "ERROR: Unbekannte Aktion", nil
	}
}

// liveTimingError marks errors that stay the same if the request is sent again, e.g. for a lane without a swimmer
func liveTimingError(err error) error {
	var status *importer.StatusError
	if errors.As(err, &status) && (status.Status == http.StatusNotFound || status.Status == http.StatusBadRequest) {
		return fmt.Errorf("%w: %w", ErrLiveTimingRefused, err)
	}
	return err
}

// AlgeTimeToDuration converts 1/10000 s, thousandths are kept
func AlgeTimeToDuration(t int) time.Duration {
	return time.Duration(t/10) * time.Millisecond
}
