package service

import (
	"errors"
	"fmt"
	"github.com/swimresults/import-service/importer"
	"github.com/swimresults/import-service/model"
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
		return "ERROR", errors.New("no meeting for live services declared")
	}

	return AlgeLivetimingRequest(meeting, request)
}

func AlgeLivetimingRequest(meeting string, request model.AlgeActionRequest) (string, error) {
	recordLiveData(meeting, LiveSourceAlge)

	var err error

	switch request.Action {
	case "PING":
		return "OK", err
	case "START":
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

		if request.Meter == 0 {
			return "OK", fmt.Errorf("[EasyWk Time Import] meter not set for E: %d, H: %d, L: %d", currentEvent, currentHeat, request.Lane)
		}
		var t time.Duration
		var err2 error

		t, err2 = AlgeTimeToDuration(request.Time)

		if err2 != nil {
			return "OK", fmt.Errorf("[EasyWk Time Import] time to duration conversion failed for: %d", request.Time)
		}

		err = importer.ImportResult(meeting, currentEvent, currentHeat, request.Lane, t, request.Meter, false, request.Finished == "yes")

		return "OK", err
	case "STOP":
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

func AlgeTimeToDuration(t int) (time.Duration, error) {
	//956128
	tStr := strconv.Itoa(t)
	tL := len(tStr)
	h, _ := strconv.Atoi(tStr[tL-4 : tL-1])
	s, _ := strconv.Atoi(tStr[:tL-4])
	m := s / 60
	H := m / 60
	s = s % 60
	m = m % 60
	fmt.Println(
		strconv.Itoa(H) + "h" +
			strconv.Itoa(m) + "m" +
			strconv.Itoa(s) + "s" +
			strconv.Itoa(h) + "ms")
	d, err := time.ParseDuration(
		strconv.Itoa(H) + "h" +
			strconv.Itoa(m) + "m" +
			strconv.Itoa(s) + "s" +
			strconv.Itoa(h) + "ms")
	return d, err
}
