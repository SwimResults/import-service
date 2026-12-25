package importer

import (
	"encoding/json"
	"fmt"
	"github.com/swimresults/import-service/model"
	"github.com/swimresults/service-core/misc"
	startModel "github.com/swimresults/swimresults-api/go/startapi"
	"os"
	"time"
)

var CurrentMeeting model.EasyWkMeeting

func SetEasyWkMeeting() {
	dat, err1 := os.ReadFile("config/live_meeting.json")
	if err1 != nil {
		println(err1.Error())
		return
	}
	err := json.Unmarshal(dat, &CurrentMeeting)
	if err != nil {
		println(err.Error())
		return
	}
	fmt.Printf("set meeting for live services to: '%s'\n", CurrentMeeting.Meeting)
}

func GetCurrentEasyWkMeetingId() string {
	return CurrentMeeting.Meeting
}

// RecordLiveData tells start-service that timing data for the meeting was received.
func RecordLiveData(meeting string, source string) error {
	return lc.RecordLiveData(meeting, source)
}

func SetHeatStartTime(meeting string, event int, heat int) error {
	_, err := hc.SetHeatStart(meeting, event, heat)
	return err
	//return SetHeatTime(event, heat, misc.TimeNow(), time.Time{})
}

// SetHeatStartTimeAt sets the start of a heat that already happened a while ago
func SetHeatStartTimeAt(meeting string, event int, heat int, at time.Time) error {
	// fails if the heat doesn't exist, the import below would create it
	if err := SetHeatStartTime(meeting, event, heat); err != nil {
		return err
	}
	return SetHeatTime(meeting, event, heat, at, time.Time{})
}

// LastStartedHeat returns the heat of the meeting that was started last
func LastStartedHeat(meeting string) (event int, heat int, startedAt time.Time, err error) {
	current, err := hc.GetCurrentHeat(meeting)
	if err != nil || current == nil {
		return 0, 0, time.Time{}, err
	}
	return current.Event, current.Number, current.StartAt, nil
}

func SetHeatFinishTime(meeting string, event int, heat int) error {
	return SetHeatTime(meeting, event, heat, time.Time{}, misc.TimeNow())
}

func SetHeatTime(meeting string, event int, heatNumber int, startAt time.Time, finishedAt time.Time) error {
	heat := startModel.Heat{
		Meeting:    meeting,
		Event:      event,
		Number:     heatNumber,
		StartAt:    startAt,
		FinishedAt: finishedAt,
	}

	_, _, err := hc.ImportHeat(heat)
	return err
}

func ImportResult(meeting string, event int, heat int, lane int, time time.Duration, meter int, reaction bool, finished bool) error {
	start := startModel.Start{
		Meeting:    meeting,
		Event:      event,
		HeatNumber: heat,
		Lane:       lane,
	}

	var rt string

	if reaction {
		rt = "reaction"
	} else if finished {
		rt = "livetiming_result"
	} else {
		rt = "lap"
	}

	result := startModel.Result{
		Time:       time,
		ResultType: rt,
	}

	if !reaction {
		result.LapMeters = meter
	}

	fmt.Printf("import result for E: %d H: %d L: %d\n", event, heat, lane)
	_, _, err := sc.ImportResult(start, result)
	return err
}
