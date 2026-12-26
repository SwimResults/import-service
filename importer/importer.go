package importer

import (
	"fmt"
	"os"
	"strings"
	"time"

	importModel "github.com/swimresults/import-service/model"
	"github.com/swimresults/swimresults-api/go/athleteapi"
	"github.com/swimresults/swimresults-api/go/meetingapi"
	"github.com/swimresults/swimresults-api/go/startapi"
)

//var startServiceUrl = "https://api.swimresults.de/start/v1/"
//var athleteServiceUrl = "https://api.swimresults.de/athlete/v1/"
//var meetingServiceUrl = "https://api.swimresults.de/meeting/v1/"

//var startServiceUrl = "http://localhost:8087/"
//var athleteServiceUrl = "http://localhost:8086/"
//var meetingServiceUrl = "http://localhost:8089/"

var startServiceUrl = os.Getenv("SR_IMPORT_START_URL")
var athleteServiceUrl = os.Getenv("SR_IMPORT_ATHLETE_URL")
var meetingServiceUrl = os.Getenv("SR_IMPORT_MEETING_URL")

// clients for the other services, see clients.go
var ec = newEventClient(meetingServiceUrl)
var hc = &heatClient{newStartAPI(startServiceUrl)}
var sc = &startClient{newStartAPI(startServiceUrl)}
var dc = &disqualificationClient{newStartAPI(startServiceUrl)}
var rc = &rankingClient{newStartAPI(startServiceUrl)}
var lc = &liveClient{newStartAPI(startServiceUrl)}
var ac = &athleteClient{newAthleteAPI(athleteServiceUrl)}
var tc = &teamClient{newAthleteAPI(athleteServiceUrl)}

// services is what an import writes to: the real services, or a stand-in that only notes the changes (see preview.go).
type services struct {
	ec eventImporter
	hc heatImporter
	sc startImporter
	dc disqualificationImporter
	rc rankingImporter
	ac athleteImporter
	tc teamImporter
}

type eventImporter interface {
	ImportEvent(event meetingapi.Event, styleName string, partNumber int) (*meetingapi.Event, bool, error)
	GetEventByMeetingAndNumber(meeting string, number int) (*meetingapi.Event, error)
}
type heatImporter interface {
	ImportHeat(heat startapi.Heat) (*startapi.Heat, bool, error)
}
type startImporter interface {
	ImportStart(start startapi.Start) (*startapi.Start, bool, error)
	ImportResult(start startapi.Start, result startapi.Result) (*startapi.Result, bool, error)
}
type disqualificationImporter interface {
	ImportDisqualification(start startapi.Start, reason string, disqType string, timeOfAnnouncement time.Time) (*startapi.Disqualification, bool, error)
}
type rankingImporter interface {
	ImportRanking(ranking startapi.Ranking) (*startapi.Ranking, bool, error)
}
type athleteImporter interface {
	ImportAthlete(athlete athleteapi.Athlete, meeting string) (*athleteapi.Athlete, bool, error)
}
type teamImporter interface {
	ImportTeam(team athleteapi.Team, meeting string) (*athleteapi.Team, bool, error)
	GetTeamsByMeeting(meeting string) (*[]athleteapi.Team, bool, error)
}

func liveServices() services {
	return services{ec: ec, hc: hc, sc: sc, dc: dc, rc: rc, ac: ac, tc: tc}
}

func IsEventImportable(ev int, ex []int, in []int) bool {
	if ex != nil && len(ex) > 0 {
		for _, e := range ex {
			if ev == e { // in exclude list -> next
				return false
			}
		}
	}

	if in != nil && len(in) > 0 {
		for _, e := range in {
			if ev == e {
				return true
			}
		}
		return false
	}

	return true

}

// substr returns everything from s until sep appears
func substr(s string, sep string) string {
	return strings.Trim(strings.SplitN(s, sep, 2)[0], " ")
}

// substrr returns everything from s that comes after sep; if sep does not occur, s is returned
func substrr(s string, substr string) string {
	s1 := strings.SplitN(s, substr, 2)
	s2 := ""
	if len(s1) > 1 {
		s2 = s1[1]
	}
	return strings.Trim(s2, " ")
}

// relayName names a relay without own name like EasyWK does in its lists ("1. Mannschaft"); all importers use
// it, so start-service finds the same relay start (matched by name and team) whatever the file format
func relayName(number int) string {
	if number <= 0 {
		number = 1
	}
	return fmt.Sprintf("%d. Mannschaft", number)
}

func trim(s string) string {
	return strings.Trim(s, " ")
}

func runImport() bool {
	return os.Getenv("SR_NO_IMPORT") == ""
}

func importError(text string, err error) {
	fmt.Println("\033[31m" + text + "\033[33m")
	fmt.Println(err)
	fmt.Println("\033[0m")
}

// importFailed prints a row that could not be imported and notes it in the statistics
func importFailed(stats *importModel.ImportFileStats, text string, err error) {
	importError(text, err)
	stats.Fail(text, err)
}

// unreadable prints a row that isn't in the expected format and notes it in the statistics
func unreadable(stats *importModel.ImportFileStats, text string, err error) {
	importError(text, err)
	stats.CouldNotRead(text, err)
}

func importWarning(text string) {
	fmt.Println("\033[35m" + text)
	fmt.Println("\033[0m")
}
