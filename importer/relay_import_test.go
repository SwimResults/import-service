package importer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/konrad2002/lenexparser/model/elements"
	"github.com/konrad2002/lenexparser/model/enums"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	importModel "github.com/swimresults/import-service/model"
)

// fakeBackend stands in for meeting-, athlete- and start-service: every import is answered with the posted
// entity plus an _id (201), and recorded for assertions.
type fakeBackend struct {
	mu       sync.Mutex
	events   map[string]map[string]any // event number -> event
	starts   []map[string]any
	results  []map[string]any // {"start": …, "result": …}
	disqs    []map[string]any // {"start": …, "disqualification": …}
	rankings []map[string]any

	stored map[string]any // answers of GET requests by path

	calls []recordedCall // every import request as it was sent
	// fail answers a request with this status instead: 0 = normal answer, -1 = close the connection
	fail func(path string, body map[string]any) int
}

type recordedCall struct {
	path string
	body map[string]any
}

func newFakeBackend(t *testing.T) *fakeBackend {
	t.Helper()
	fb := &fakeBackend{events: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(fb.handle))
	t.Cleanup(srv.Close)

	oldEc, oldHc, oldSc, oldDc, oldRc, oldAc, oldTc := ec, hc, sc, dc, rc, ac, tc
	t.Cleanup(func() { ec, hc, sc, dc, rc, ac, tc = oldEc, oldHc, oldSc, oldDc, oldRc, oldAc, oldTc })
	ec = newEventClient(srv.URL)
	hc = &heatClient{newStartAPI(srv.URL)}
	sc = &startClient{newStartAPI(srv.URL)}
	dc = &disqualificationClient{newStartAPI(srv.URL)}
	rc = &rankingClient{newStartAPI(srv.URL)}
	ac = &athleteClient{newAthleteAPI(srv.URL)}
	tc = &teamClient{newAthleteAPI(srv.URL)}

	t.Setenv("SR_NO_IMPORT", "")
	return fb
}

func (fb *fakeBackend) handle(w http.ResponseWriter, r *http.Request) {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")

	if r.Method == http.MethodGet {
		if data, found := fb.stored[r.URL.Path]; found {
			_ = json.NewEncoder(w).Encode(data)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/team/meet/"):
			_, _ = io.WriteString(w, "[]")
		case strings.HasPrefix(r.URL.Path, "/event/meet/"):
			parts := strings.Split(r.URL.Path, "/")
			ev, ok := fb.events[parts[len(parts)-1]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"not found"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(ev)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		}
		return
	}

	var body map[string]any
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &body)

	var sent map[string]any
	_ = json.Unmarshal(b, &sent)
	fb.calls = append(fb.calls, recordedCall{r.URL.Path, sent})
	if fb.fail != nil {
		if status := fb.fail(r.URL.Path, sent); status == -1 {
			panic(http.ErrAbortHandler)
		} else if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"message":"failed on purpose"}`)
			return
		}
	}

	withId := func(m any) map[string]any {
		e, _ := m.(map[string]any)
		if e == nil {
			e = map[string]any{}
		}
		if id, _ := e["_id"].(string); id == "" {
			// from the content, not a counter: parallel imports would get different ids on every run
			e["_id"] = contentId(e)
		}
		return e
	}

	var answer map[string]any
	status := http.StatusCreated
	switch r.URL.Path {
	case "/event/import":
		answer = withId(body["event"])
		fb.events[fmt.Sprint(answer["number"])] = answer
	case "/team/import":
		answer = withId(body["team"])
	case "/athlete/import":
		answer = withId(body["athlete"])
	case "/ranking/import":
		answer = withId(body["ranking"])
		fb.rankings = append(fb.rankings, answer)
	case "/heat/import":
		answer = withId(body["heat"])
	case "/start/import":
		answer = withId(body["start"])
		fb.starts = append(fb.starts, answer)
	case "/result/import":
		answer, _ = body["result"].(map[string]any)
		fb.results = append(fb.results, body)
	case "/certificate/import":
		answer = body
	case "/disqualification/import":
		answer = withId(body["disqualification"])
		fb.disqs = append(fb.disqs, body)
		status = http.StatusOK
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

func contentId(e map[string]any) string {
	b, _ := json.Marshal(e)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

func (fb *fakeBackend) relayStarts() []map[string]any {
	var relays []map[string]any
	for _, s := range fb.starts {
		if s["is_relay"] == true {
			relays = append(relays, s)
		}
	}
	return relays
}

func (fb *fakeBackend) resultsFor(event float64, name string, team string) map[string]float64 {
	times := map[string]float64{}
	for _, r := range fb.results {
		s := r["start"].(map[string]any)
		if s["event"] == event && s["athlete_name"] == name && s["athlete_team_name"] == team {
			res := r["result"].(map[string]any)
			key := fmt.Sprint(res["result_type"])
			if m, ok := res["lap_meters"]; ok {
				key += fmt.Sprintf("@%v", m)
			}
			times[key] = res["time"].(float64)
		}
	}
	return times
}

// lenexRelayFixture mirrors the EasyWK exports of IESC: a relay entry without heat, lane and name
// (meldeergebnis, IESC26) and a relay with heat, lane, result, splits, positions and age group rank (IESC25)
const lenexRelayFixture = `<?xml version="1.0" encoding="UTF-8"?>
<LENEX version="3.0">
  <MEETS>
    <MEET city="Marienberg" course="SCM" name="Test" nation="GER">
      <AGEDATE type="YEAR" value="2025-01-01" />
      <SESSIONS>
        <SESSION number="1" date="2025-12-13" daytime="08:45">
          <EVENTS>
            <EVENT eventid="1" number="1" gender="F" round="TIM" order="1">
              <SWIMSTYLE stroke="FREE" relaycount="1" distance="50" />
              <AGEGROUPS>
                <AGEGROUP agegroupid="1" agemax="-1" agemin="-1" name="Offene Wertung">
                  <RANKINGS><RANKING place="1" resultid="100" /></RANKINGS>
                </AGEGROUP>
              </AGEGROUPS>
              <HEATS><HEAT heatid="1001" number="1" daytime="09:00" /></HEATS>
            </EVENT>
            <EVENT eventid="11" number="11" gender="X" round="TIM" order="11">
              <SWIMSTYLE stroke="FREE" relaycount="4" distance="50" />
              <AGEGROUPS>
                <AGEGROUP agegroupid="1" agemax="16" agemin="11" name="Jahrgänge 2009 bis 2014">
                  <RANKINGS>
                    <RANKING place="1" resultid="179" />
                    <RANKING place="2" resultid="178" />
                  </RANKINGS>
                </AGEGROUP>
              </AGEGROUPS>
              <HEATS>
                <HEAT heatid="11000" number="0" />
                <HEAT heatid="11002" number="2" daytime="13:31" />
              </HEATS>
            </EVENT>
            <EVENT eventid="23" number="22" gender="X" round="TIM" order="22">
              <SWIMSTYLE stroke="MEDLEY" relaycount="4" distance="50" />
            </EVENT>
          </EVENTS>
        </SESSION>
      </SESSIONS>
      <CLUBS>
        <CLUB name="ST Erzgebirge" nation="GER" region="13" code="5134">
          <ATHLETES>
            <ATHLETE athleteid="53" birthdate="2012-01-01" gender="F" lastname="Muster" firstname="Erika" license="0">
              <ENTRIES><ENTRY eventid="1" entrytime="00:00:35.00" heatid="1001" lane="3" /></ENTRIES>
              <RESULTS><RESULT resultid="100" eventid="1" swimtime="00:00:34.10" lane="3" heatid="1001" points="300" /></RESULTS>
            </ATHLETE>
          </ATHLETES>
          <RELAYS>
            <RELAY number="1" gender="X" agemin="-1" agemax="-1" name="">
              <ENTRIES>
                <ENTRY eventid="11" entrytime="00:02:14.15" lane="1" heatid="11002" />
                <ENTRY eventid="23" entrytime="00:02:22.00" />
              </ENTRIES>
              <RESULTS>
                <RESULT resultid="178" eventid="11" swimtime="00:02:36.61" lane="1" heatid="11002">
                  <SPLITS>
                    <SPLIT distance="50" swimtime="00:00:34.18" />
                    <SPLIT distance="100" swimtime="00:01:09.41" />
                  </SPLITS>
                  <RELAYPOSITIONS>
                    <RELAYPOSITION athleteid="53" number="1" />
                  </RELAYPOSITIONS>
                </RESULT>
              </RESULTS>
            </RELAY>
            <RELAY number="2" gender="X" agemin="-1" agemax="-1" name="">
              <ENTRIES><ENTRY eventid="11" entrytime="00:02:13.30" lane="3" heatid="11002" /></ENTRIES>
              <RESULTS>
                <RESULT resultid="179" eventid="11" swimtime="00:02:05.42" lane="3" heatid="11002" />
              </RESULTS>
            </RELAY>
            <RELAY number="3" gender="X" agemin="-1" agemax="-1" name="Mixed A">
              <ENTRIES><ENTRY eventid="11" entrytime="00:02:30.00" lane="4" heatid="11002" /></ENTRIES>
              <RESULTS>
                <RESULT resultid="180" eventid="11" status="DSQ" comment="Wechsel" lane="4" heatid="11002" />
              </RESULTS>
            </RELAY>
            <RELAY number="4" gender="X" agemin="-1" agemax="-1" name="">
              <ENTRIES><ENTRY eventid="11" entrytime="00:02:40.00" heatid="11000" /></ENTRIES>
            </RELAY>
          </RELAYS>
        </CLUB>
      </CLUBS>
    </MEET>
  </MEETS>
</LENEX>`

func TestImportLenexFile_Relays(t *testing.T) {
	fb := newFakeBackend(t)

	file := filepath.Join(t.TempDir(), "relays.lef")
	require.NoError(t, os.WriteFile(file, []byte(lenexRelayFixture), 0o644))

	features := []string{"event", "heat", "result", "disqualification"}
	stats, err := ImportLenexFile(file, "TEST25", nil, nil, features, importModel.ImportSetting{TimeZone: "Europe/Berlin"}, nil)
	require.NoError(t, err)
	require.NotNil(t, stats)

	var relays []string
	for _, s := range fb.relayStarts() {
		assert.Equal(t, "ST Erzgebirge", s["athlete_team_name"])
		assert.NotEmpty(t, s["athlete_team"], "relay start must carry the team id")
		relays = append(relays, fmt.Sprintf("%v|%v|%v|%v", s["event"], s["athlete_name"], s["heat_number"], s["lane"]))
	}
	assert.ElementsMatch(t, []string{
		"11|1. Mannschaft|2|1",     // entry
		"22|1. Mannschaft|0|<nil>", // entry without heat and lane (event id 23 = number 22)
		"11|1. Mannschaft|2|1",     // result
		"11|2. Mannschaft|2|3",     // entry
		"11|2. Mannschaft|2|3",     // result
		"11|Mixed A|2|4",           // entry
		"11|Mixed A|2|4",           // result (DSQ)
	}, relays, "relay number 4 is in heat 0 (withdrawn) and must be skipped")

	// relay results carry rank, age group rank and certification
	for _, s := range fb.relayStarts() {
		if s["athlete_name"] == "2. Mannschaft" && s["certified"] == true {
			assert.Equal(t, float64(1), s["rank"])
			ranks := s["ranks"].([]any)
			require.Len(t, ranks, 1)
			assert.NotEmpty(t, ranks[0].(map[string]any)["ranking_id"])
		}
		if s["athlete_name"] == "Mixed A" {
			_, hasRank := s["rank"]
			assert.False(t, hasRank, "a relay without place must not get a rank")
		}
	}

	assert.Equal(t, map[string]float64{
		"registration": 134150000000,
		"lap@50":       34180000000,
		"lap@100":      69410000000,
		"result_list":  156610000000,
	}, fb.resultsFor(11, "1. Mannschaft", "ST Erzgebirge"))
	assert.Equal(t, map[string]float64{"registration": 142000000000}, fb.resultsFor(22, "1. Mannschaft", "ST Erzgebirge"))

	require.Len(t, fb.disqs, 1)
	disqStart := fb.disqs[0]["start"].(map[string]any)
	assert.Equal(t, "Mixed A", disqStart["athlete_name"])
	assert.Equal(t, true, disqStart["is_relay"])
	assert.Equal(t, "disqualified", fb.disqs[0]["disqualification"].(map[string]any)["type"])

	// the individual athlete keeps working as before
	assert.Equal(t, map[string]float64{"registration": 35000000000, "result_list": 34100000000}, fb.resultsFor(1, "Erika Muster", "ST Erzgebirge"))
}

func TestImportDsvResultFile_Relays(t *testing.T) {
	fb := newFakeBackend(t)

	_, err := ImportDsvResultFile("../assets/Ergebnisdatei.dsv6", "TEST19", nil, []int{11})
	require.NoError(t, err)

	relays := fb.relayStarts()
	require.NotEmpty(t, relays)
	for _, s := range relays {
		assert.Equal(t, float64(11), s["event"])
		assert.NotEmpty(t, s["athlete_team"], "relay start must carry the team id")
		assert.NotEmpty(t, s["athlete_meeting_id"])
	}
	first := relays[0]
	assert.Equal(t, "1. Mannschaft", first["athlete_name"])
	assert.Equal(t, "Aqua Berlin e.V.", first["athlete_team_name"])
	assert.Equal(t, float64(1), first["rank"])

	// STERGEBNIS: 11;E;11001;1;;1;5;Aqua Berlin e.V.;5663;00:02:02,67 and its STZWISCHENZEIT rows
	times := fb.resultsFor(11, "1. Mannschaft", "Aqua Berlin e.V.")
	assert.Equal(t, float64(122670000000), times["result_list"])
	assert.Equal(t, float64(31540000000), times["lap@50"])
	assert.Equal(t, float64(63240000000), times["lap@100"])
}

// settings for the PDF files of EasyWk
var easyWkStartList = importModel.ImportPdfStartListSettings{
	EventSeparator:         "Wettkampf ",
	EventRequiredStrings:   []string{"Meldezeit"},
	EventNumberSeparator:   "-",
	DistanceSeparator:      "m",
	GenderMapping:          [3][2]string{{"männlich", "MALE"}, {"weiblich", "FEMALE"}, {"mixed", "MIXED"}},
	HeatSeparator:          "Lauf",
	HeatSkipStrings:        []string{"Finalabschnittes"},
	HeatRequiredStrings:    []string{"Uhr", "Meldezeit"},
	HeatNumberSeparator:    "/",
	HeatTimeLeftSeparator:  "ca.",
	HeatTimeRightSeparator: "Uhr",
	HeatTimeLayout:         "15:04",
	LaneSeparator:          "Bahn",
	LaneSkipStrings:        []string{"Uhr", "Meldezeit"},
	LaneNumberPattern:      "[0-9]+",
	YearPattern:            "[0-9]{4}",
	YearOpenString:         "Offen",
	SwimTimePattern:        "[0-9]{2}:[0-9]{2},[0-9]{2}",
}

var easyWkResultList = importModel.ImportPdfResultListSettings{
	OncePerEvent:                true,
	EventSeparator:              "Wettkampf ",
	EventRequiredStrings:        []string{"Endzeit"},
	EventNumberSeparator:        "-",
	DistanceSeparator:           "m",
	GenderMapping:               [3][2]string{{"männlich", "MALE"}, {"weiblich", "FEMALE"}, {"mixed", "MIXED"}},
	RatingSeparators:            []string{"Jahrgänge", "Offene Wertung"},
	ResultSeparator:             "Endzeit",
	ResultEndCutStrings:         []string{"disqualifiziert", "abgemeldet", "nicht am Start", "erzeugt mit"},
	ResultPattern:               `[0-9]*\..*[0-9]{4}.*[0-9]{2}:[0-9]{2},[0-9]{2}`,
	DisqualificationTimePattern: "[0-9]{2}:[0-9]{2}",
	YearPattern:                 "[0-9]{4}",
	SwimTimePattern:             "[0-9]{2}:[0-9]{2},[0-9]{2}",
}

func TestImportPdfStartList_Relays(t *testing.T) {
	fb := newFakeBackend(t)

	// Wettkampf 11 - 4x50m Freistil mixed, Lauf 1/3: Bahn 1 1. Mannschaft (X)  2009 SC Eintracht Berlin e.V. 02:47,31 …
	_, err := ImportPdfStartListFile("../assets/ME_25.pdf", "TEST22", nil, []int{11}, easyWkStartList)
	require.NoError(t, err)

	assert.Equal(t, "4x50", fb.events["11"]["relay_distance"])
	assert.Equal(t, float64(200), fb.events["11"]["distance"])

	relays := fb.relayStarts()
	require.NotEmpty(t, relays)
	assert.Len(t, fb.starts, len(relays), "no athlete starts in a relay event")
	first := relays[0]
	assert.Equal(t, "1. Mannschaft", first["athlete_name"], "gender suffix (X) is removed")
	assert.Equal(t, "SC Eintracht Berlin e.V.", first["athlete_team_name"])
	assert.Equal(t, float64(1), first["heat_number"])
	assert.Equal(t, float64(1), first["lane"])
}

func TestImportPdfResultList_Relays(t *testing.T) {
	fb := newFakeBackend(t)
	fb.events["11"] = map[string]any{"_id": "0000000000000000000000aa", "number": 11, "distance": 200, "relay_distance": "4x50"}

	// Wettkampf 11 - 4x50m Freistil mixed … Endzeit1. 1. Mannschaft2006Aqua Berlin e.V.02:02,6724Sieg, Joshua2006 (M)50m: …
	_, err := ImportPdfResultListFile("../assets/Protokoll_24.pdf", "TEST19", nil, []int{11}, easyWkResultList)
	require.NoError(t, err)

	var rows []string
	for _, s := range fb.relayStarts() {
		rows = append(rows, fmt.Sprintf("%v|%v|%v", s["rank"], s["athlete_name"], s["athlete_team_name"]))
	}
	assert.Equal(t, []string{
		"1|1. Mannschaft|Aqua Berlin e.V.",
		"2|1. Mannschaft|SV 1919 Grimma",
		"3|1. Mannschaft|ST Erzgebirge",
		"4|1. Mannschaft|ATSV Freiberg e.V.",
		"5|2. Mannschaft|Aqua Berlin e.V.",
		"6|1. Mannschaft|SV Zwickau von 1904",
		"7|1. Mannschaft|SC Eintracht Berlin e.V.",
		"8|1. Mannschaft|Plavecky klub Litvinov",
		"9|2. Mannschaft|SC Eintracht Berlin e.V.",
		"10|2. Mannschaft|Plavecky klub Litvinov",
	}, rows)
	assert.Equal(t, float64(122670000000), fb.resultsFor(11, "1. Mannschaft", "Aqua Berlin e.V.")["result_list@200"])
}

func TestParsePdfDistance(t *testing.T) {
	for in, want := range map[string][2]any{"100": {100, ""}, "4x50": {200, "4x50"}, "8X25": {200, "8X25"}} {
		d, relay, err := parsePdfDistance(in)
		assert.NoError(t, err)
		assert.Equal(t, want[0], d, in)
		assert.Equal(t, want[1], relay, in)
	}
	_, _, err := parsePdfDistance("abc")
	assert.Error(t, err)
}

func TestLenexRelayNames(t *testing.T) {
	relays := []elements.Relay{
		{Number: 1, Gender: enums.EventGenderMixed},
		{Number: 1, Gender: enums.EventGenderMixed}, // exported twice with the same number
		{Number: 2, Gender: enums.EventGenderMixed},
		{Number: 1, Gender: enums.EventGenderFemale}, // numbers are per gender
		{Number: 1, Gender: enums.EventGenderFemale},
		{Number: 1, Gender: enums.EventGenderMale, Name: "Herren A"},
	}
	assert.Equal(t, []string{"1. Mannschaft", "3. Mannschaft", "2. Mannschaft", "1. Mannschaft", "2. Mannschaft", "Herren A"}, lenexRelayNames(relays))
}
