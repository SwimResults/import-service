package importer

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	importModel "github.com/swimresults/import-service/model"
)

// state describes all data of the meeting without ids, to compare a preview with the real import
func (p *preview) state() []string {
	var lines []string
	for number := range p.events {
		lines = append(lines, fmt.Sprintf("event %d", number))
	}
	for key, h := range p.heats {
		t := h.now.StartEstimation.UTC()
		lines = append(lines, fmt.Sprintf("heat %v %s", key, t.Format("2006-01-02 15:04")))
	}
	for _, r := range p.rankings {
		lines = append(lines, fmt.Sprintf("ranking %d %s %s %s %s", r.Event, r.Name, r.Gender, r.LenexId, r.DsvId))
	}
	// Clubs and swimmers are compared by their starts (assertSamePeople): the preview doesn't know the profiles outside of
	// this meeting, which may be spelled in another way or share a wrong DSV id.
	for event, starts := range p.starts {
		for _, s := range starts {
			s := previewStart{now: s.now}
			b, _ := json.Marshal(s.describe(p.rankings))
			lines = append(lines, fmt.Sprintf("start %d %d %s", event, s.now.AthleteMeetingId, b))
		}
	}
	slices.Sort(lines)
	return lines
}

// TestPreviewMatchesImport compares the preview with a real import. It writes into the services, so it only runs against a
// local stack, with a meeting id that is not used yet:
//
//	SR_TEST_PREVIEW_MEETING=X90 SR_IMPORT_START_URL=http://localhost:8087/ SR_IMPORT_ATHLETE_URL=http://localhost:8083/ \
//	SR_IMPORT_MEETING_URL=http://localhost:8089/ go test ./importer -run TestPreviewMatchesImport -v
func TestPreviewMatchesImport(t *testing.T) {
	base := os.Getenv("SR_TEST_PREVIEW_MEETING")
	if base == "" {
		t.Skip("SR_TEST_PREVIEW_MEETING is not set")
	}
	examples := lenexExamples(t)
	features := []string{"event", "age_group", "heat", "start", "result", "disqualification"}
	settings := importModel.ImportSetting{TimeZone: "Europe/Berlin", PdfStartListSettings: easyWkStartList, PdfResultListSettings: easyWkResultList}

	files := []importModel.ImportFileRequest{
		{Meeting: base + "A", FileExtension: "DSV", FileType: "DEFINITION", Url: "../assets/2022-12-04-Marienbe-Wk.dsv6"},
		{Meeting: base + "A", FileExtension: "DSV", FileType: "RESULT_LIST", Url: "../assets/2022-12-04-Marienbe-Pr.dsv6"},
		{Meeting: base + "B", FileExtension: "LEF", Url: examples + "/iesc25.lef", Features: []string{"event", "heat", "start"}},
		{Meeting: base + "B", FileExtension: "LEF", Url: examples + "/iesc25.lef", Features: features},
		{Meeting: base + "C", FileExtension: "LEF", Url: examples + "/mdm25.lef", Features: features},
		{Meeting: base + "D", FileExtension: "DSV", FileType: "RESULT_LIST", Url: "../assets/KKJS_Ergebnis.dsv7"},
		// one meeting in several formats
		{Meeting: base + "E", FileExtension: "PDF", FileType: "START_LIST", Url: "../assets/ME_25.pdf"},
		{Meeting: base + "E", FileExtension: "PDF", FileType: "RESULT_LIST", Url: "../assets/Protokoll_25.pdf"},
		{Meeting: base + "E", FileExtension: "LEF", Url: examples + "/iesc25.lef", Features: features},
	}
	for i, r := range files {
		t.Run(fmt.Sprintf("%d %s %s", i, r.FileExtension, r.Url), func(t *testing.T) {
			p, err := loadPreview(r.Meeting)
			require.NoError(t, err)
			run := func(s services) (*importModel.ImportFileStats, error) {
				switch {
				case r.FileExtension == "LEF":
					return s.importLenexFile(r.Url, r.Meeting, nil, nil, r.Features, settings, nil)
				case r.FileType == "START_LIST":
					return s.importPdfStartListFile(r.Url, r.Meeting, nil, nil, settings.PdfStartListSettings)
				case r.FileExtension == "PDF":
					return s.importPdfResultListFile(r.Url, r.Meeting, nil, nil, settings.PdfResultListSettings)
				case r.FileType == "DEFINITION":
					return s.importDsvDefinitionFile(r.Url, r.Meeting, nil, nil)
				}
				return s.importDsvResultFile(r.Url, r.Meeting, nil, nil)
			}

			expected, err := run(p.services())
			require.NoError(t, err)
			stats, err := run(liveServices())
			require.NoError(t, err)
			assert.Equal(t, stats.Failed, expected.Failed)
			assert.Len(t, expected.Problems, len(stats.Problems))

			after, err := loadPreview(r.Meeting)
			require.NoError(t, err)
			want, got := after.state(), p.state()
			t.Logf("%d lines, %d failed, %d unreadable", len(want), stats.Failed, stats.Unreadable)
			assertSameLines(t, want, got)
			assertSamePeople(t, p, after)

			again, err := Preview(r, settings)
			require.NoError(t, err)
			for _, e := range again.Events {
				if len(e.Starts)+len(e.Heats)+e.NewHeats+len(e.NewRankings) > 0 || e.New {
					b, _ := json.Marshal(e.Starts[:min(2, len(e.Starts))])
					t.Errorf("event %d would change again: %d starts, %d heats %s", e.Number, len(e.Starts), len(e.Heats), b)
				}
			}
			assert.Empty(t, again.NewTeams)
			assert.Empty(t, again.NewAthletes)
		})
	}
}

// assertSamePeople checks that starts belong to the same swimmer and club in both, whatever their ids are
func assertSamePeople(t *testing.T, expected, real *preview) {
	t.Helper()
	ids := map[string]string{}
	for event, starts := range expected.starts {
		for _, s := range starts {
			for _, r := range real.starts[event] {
				if r.now.HeatNumber != s.now.HeatNumber || r.now.Lane != s.now.Lane || r.now.AthleteName != s.now.AthleteName ||
					r.now.AthleteYear != s.now.AthleteYear || r.now.AthleteTeamName != s.now.AthleteTeamName {
					continue
				}
				for _, pair := range [][2]string{{"athlete " + s.now.Athlete, r.now.Athlete}, {"team " + s.now.AthleteTeam, r.now.AthleteTeam}} {
					if known, found := ids[pair[0]]; found && known != pair[1] {
						t.Errorf("%s (%d) in event %d: %s is somebody else after the import", s.now.AthleteName, s.now.AthleteYear, event, pair[0])
					}
					ids[pair[0]] = pair[1]
				}
			}
		}
	}
}

func assertSameLines(t *testing.T, want, got []string) {
	t.Helper()
	count := map[string]int{}
	for _, l := range want {
		count[l]++
	}
	for _, l := range got {
		count[l]--
	}
	shown := 0
	for l, n := range count {
		if n != 0 && shown < 12 {
			shown++
			t.Errorf("%+d (+ only after the import, - only in the preview): %s", n, l)
		}
	}
}
