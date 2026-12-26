package importer

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	importModel "github.com/swimresults/import-service/model"
	"github.com/swimresults/swimresults-api/go/athleteapi"
	"github.com/swimresults/swimresults-api/go/meetingapi"
	"github.com/swimresults/swimresults-api/go/startapi"
)

func (fb *fakeBackend) knowStyles() {
	fb.stored = map[string]any{}
	for _, style := range []string{"FREE", "BACK", "BREAST", "FLY", "MEDLEY", "F", "S", "R", "B", "L", "Freistil", "Schmetterling"} {
		fb.stored["/style/name/"+style] = map[string]any{"name": style}
	}
}

func TestPreview_WritesNothing(t *testing.T) {
	settings := importModel.ImportSetting{TimeZone: "Europe/Berlin", PdfStartListSettings: easyWkStartList, PdfResultListSettings: easyWkResultList}
	for name, r := range map[string]importModel.ImportFileRequest{
		"definition": {FileExtension: "DSV", FileType: "DEFINITION", Url: "../assets/2022-12-04-Marienbe-Wk.dsv6"},
		"dsv":        {FileExtension: "DSV", FileType: "RESULT_LIST", Url: "../assets/KKJS_Ergebnis.dsv7"},
		"lenex":      {FileExtension: "LEF", Url: "../assets/260419-Magdeburg-Pr.LEF", Features: allLenexFeatures},
		"start list": {FileExtension: "PDF", FileType: "START_LIST", Url: "../assets/ME_25.pdf", IncludeEvents: []int{1, 2, 11}},
		"results":    {FileExtension: "PDF", FileType: "RESULT_LIST", Url: "../assets/Protokoll_25.pdf"},
	} {
		t.Run(name, func(t *testing.T) {
			fb := newFakeBackend(t)
			fb.knowStyles()
			r.Meeting = "T"
			preview, err := Preview(r, settings)
			require.NoError(t, err)
			assert.Empty(t, fb.calls, "a preview must not write")
			if name == "results" { // needs the events
				assert.NotZero(t, preview.Failed)
				return
			}
			assert.Zero(t, preview.Failed, preview.Problems)
			assert.NotEmpty(t, preview.Events)
		})
	}
}

func TestPreview_ServiceNotReachable(t *testing.T) {
	newFakeBackend(t)
	sc = &startClient{newStartAPI("http://127.0.0.1:1")}
	_, err := Preview(importModel.ImportFileRequest{Meeting: "T", FileExtension: "DSV", FileType: "RESULT_LIST", Url: "../assets/KKJS_Ergebnis.dsv7"}, importModel.ImportSetting{})
	assert.ErrorIs(t, err, ErrPreviewData, "an empty meeting must not be assumed")
}

func TestPreview_Changes(t *testing.T) {
	fb := newFakeBackend(t)
	fb.knowStyles()
	id := func(n string) string { return "aaaaaaaaaaaaaaaaaaaaaa" + n }
	team := athleteapi.Team{Identifier: id("01"), Name: "SV Muster"}
	fb.stored["/team/meet/T"] = []athleteapi.Team{team}
	fb.stored["/athlete/meet/T"] = []athleteapi.Athlete{
		{Identifier: id("02"), Name: "Max Muster", Alias: []string{"maxmuster"}, Year: 2010, Team: team},
		{Identifier: id("03"), Name: "Tom Test", Alias: []string{"tomtest"}, Year: 2010, Team: team},
	}
	fb.stored["/event/meet/T"] = []meetingapi.Event{{Identifier: id("04"), Number: 1}}
	begin := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	fb.stored["/heat/meet/T"] = []startapi.Heat{{Identifier: id("05"), Event: 1, Number: 1, StartEstimation: begin}}
	fb.stored["/ranking/meet/T"] = []startapi.Ranking{{Identifier: id("06"), Event: 1, Name: "Offen"}}
	start := func(n string, lane int, athlete, name string, results ...startapi.Result) startapi.Start {
		return startapi.Start{Identifier: id(n), Meeting: "T", Event: 1, HeatNumber: 1, Lane: lane, Athlete: id(athlete), AthleteName: name,
			AthleteYear: 2010, AthleteTeam: team.Identifier, AthleteTeamName: team.Name, Results: results}
	}
	live := startapi.Result{ResultType: "livetiming_result", Time: 60 * time.Second, AddedAt: begin}
	fb.stored["/start/meet/T"] = []startapi.Start{
		start("11", 1, "02", "Max Muster", live),
		start("12", 2, "03", "Tom Test"),
		start("13", 3, "03", "Not Listed"),
	}

	p, err := loadPreview("T")
	require.NoError(t, err)
	s := p.services()

	// confirmed time with a place
	row := startapi.Start{Meeting: "T", Event: 1, AthleteName: "Muster, Max", AthleteYear: 2010, AthleteTeamName: "SV Muster",
		Ranks: []startapi.Rank{{Rank: 1, Ranking: startapi.Ranking{Name: "Offen"}}}}
	_, created, err := s.sc.ImportStart(row)
	require.NoError(t, err)
	assert.False(t, created)
	_, _, err = s.sc.ImportResult(row, startapi.Result{ResultType: "result_list", Time: 60 * time.Second})
	require.NoError(t, err)
	// the lane goes to somebody else
	other, _, err := s.ac.ImportAthlete(athleteapi.Athlete{Name: "Neu, Nora", Year: 2011, Team: team}, "T")
	require.NoError(t, err)
	_, created, err = s.sc.ImportStart(startapi.Start{Meeting: "T", Event: 1, HeatNumber: 1, Lane: 2, Athlete: other.Identifier,
		AthleteName: "Neu, Nora", AthleteYear: 2011, AthleteTeam: team.Identifier, AthleteTeamName: "SV Muster"})
	require.NoError(t, err)
	assert.False(t, created)
	_, _, err = s.hc.ImportHeat(startapi.Heat{Meeting: "T", Event: 1, Number: 1, StartEstimation: begin.Add(5 * time.Minute)})
	require.NoError(t, err)

	report := p.report(nil)
	require.Len(t, report.Events, 1)
	e := report.Events[0]
	assert.Equal(t, []string{"Nora Neu (2011)"}, report.NewAthletes)
	assert.Empty(t, report.NewTeams)
	assert.Equal(t, []importModel.PreviewHeat{{Number: 1, Old: "2026-01-01T09:00:00Z", New: "2026-01-01T09:05:00Z"}}, e.Heats)
	require.Len(t, e.Starts, 2)
	assert.Equal(t, 1, e.OtherPerson)
	assert.False(t, e.Starts[0].OtherPerson)
	assert.Equal(t, []importModel.PreviewChange{
		{Field: "time_confirmed", Old: "1:00,00", New: "1:00,00"},
		{Field: "place", Detail: "Offen", New: "1"},
	}, e.Starts[0].Changes)
	assert.True(t, e.Starts[1].OtherPerson)
	assert.Equal(t, "Tom Test", e.Starts[1].Name, "the row shows who has the start now")
	assert.Contains(t, e.Starts[1].Changes, importModel.PreviewChange{Field: "name", Old: "Tom Test", New: "Nora Neu"})
	require.Len(t, e.NotInFile, 1)
	assert.Equal(t, "Not Listed", e.NotInFile[0].Name)
	assert.Empty(t, fb.calls)
}

func TestSwimTime(t *testing.T) {
	for want, d := range map[string]time.Duration{
		"": 0, "0:31,99": 31990 * time.Millisecond, "1:00,00": time.Minute, "17:05,30": 17*time.Minute + 5300*time.Millisecond,
	} {
		assert.Equal(t, want, swimTime(d))
	}
}

func TestCouldNotRead(t *testing.T) {
	fb := newFakeBackend(t)
	fb.knowStyles()
	text := "Wettkampf 1 - 50m Freistil männlich Meldezeit Lauf x/1 (ca. 09:00 Uhr) Meldezeit"
	stats, err := ImportPdfStartList(text, "T", nil, nil, easyWkStartList)
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Unreadable)
	assert.Len(t, stats.UnreadableRows, 1)
	assert.Zero(t, stats.Failed)
}
