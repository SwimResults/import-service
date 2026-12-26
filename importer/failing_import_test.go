package importer

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/konrad2002/lenexparser/model/elements"
	"github.com/konrad2002/lenexparser/model/enums"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	importModel "github.com/swimresults/import-service/model"
	"github.com/swimresults/swimresults-api/go/athleteapi"
)

var allLenexFeatures = []string{"event", "heat", "result", "disqualification"}

func importLenex(t *testing.T, content string) (*importModel.ImportFileStats, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "test.lef")
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	return ImportLenexFile(file, "T", nil, nil, allLenexFeatures, importModel.ImportSetting{TimeZone: "Europe/Berlin"}, nil)
}

func (fb *fakeBackend) count(path string) int {
	n := 0
	for _, call := range fb.calls {
		if call.path == path {
			n++
		}
	}
	return n
}

// failNth rejects every nth request to the path
func failNth(path string, nth int) func(string, map[string]any) int {
	n := 0
	return func(p string, _ map[string]any) int {
		if p != path {
			return 0
		}
		if n++; n%nth == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
}

func TestDsvImportGoesOnAfterFailedRequests(t *testing.T) {
	for _, path := range []string{"/team/import", "/athlete/import", "/start/import", "/result/import", "/disqualification/import", "/ranking/import"} {
		t.Run(path, func(t *testing.T) {
			fb := newFakeBackend(t)
			fb.fail = failNth(path, 10)
			stats, err := ImportDsvResultFile("../assets/KKJS_Ergebnis.dsv7", "T", nil, nil)
			require.NoError(t, err)
			assert.Equal(t, fb.count(path)/10, stats.Failed)
			assert.NotEmpty(t, stats.Problems)
			assert.Positive(t, stats.Imported.Results)
		})
	}
	t.Run("definition", func(t *testing.T) {
		fb := newFakeBackend(t)
		fb.fail = failNth("/event/import", 10)
		stats, err := ImportDsvDefinitionFile("../assets/2023-12-10-Marienbe-Wk.dsv7", "T", nil, nil)
		require.NoError(t, err)
		assert.Equal(t, 7, stats.Failed)
		assert.Equal(t, 63, stats.Imported.Events)
	})
}

func TestDsvImportStopsWithoutService(t *testing.T) {
	fb := newFakeBackend(t)
	fb.fail = func(path string, _ map[string]any) int {
		if path == "/start/import" {
			return -1
		}
		return 0
	}
	stats, err := ImportDsvResultFile("../assets/KKJS_Ergebnis.dsv7", "T", nil, nil)
	require.ErrorContains(t, err, "not reachable", "although the other services answer")
	assert.Equal(t, 5, stats.Failed)

	fb.fail = func(string, map[string]any) int { return -1 }
	stats, err = ImportDsvResultFile("../assets/KKJS_Ergebnis.dsv7", "T", nil, nil)
	require.ErrorContains(t, err, "not reachable")
	assert.Equal(t, 5, stats.Failed)
}

func TestDsvWrongKindOfFile(t *testing.T) {
	newFakeBackend(t)
	_, err := ImportDsvResultFile("../assets/2023-12-10-Marienbe-Wk.dsv7", "T", nil, nil)
	require.Error(t, err)
	_, err = ImportDsvDefinitionFile("../assets/KKJS_Ergebnis.dsv7", "T", nil, nil)
	require.Error(t, err)
}

func TestLenexReportsFailedStarts(t *testing.T) {
	fb := newFakeBackend(t)
	fb.fail = failNth("/start/import", 1)
	stats, err := importLenex(t, lenexRelayFixture)
	require.NoError(t, err)
	assert.Equal(t, fb.count("/start/import"), stats.Failed)
	assert.Zero(t, stats.Imported.Starts)
	assert.Contains(t, strings.Join(stats.Problems, "\n"), "result of 'Erika Muster' (ST Erzgebirge): event 1, start")
}

func TestLenexSkipsEventThatCantBeCreated(t *testing.T) {
	fb := newFakeBackend(t)
	fb.fail = func(path string, body map[string]any) int {
		if path == "/event/import" && body["event"].(map[string]any)["number"] == 11.0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	stats, err := importLenex(t, lenexRelayFixture)
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Failed)
	assert.Equal(t, 2, stats.Imported.Events)
	for _, start := range fb.starts {
		assert.NotEqual(t, 11.0, start["event"])
	}
	assert.NotEmpty(t, fb.starts)
}

func TestLenexWithoutMeeting(t *testing.T) {
	newFakeBackend(t)
	_, err := importLenex(t, `<LENEX version="3.0"><MEETS></MEETS></LENEX>`)
	require.ErrorContains(t, err, "no meeting")
}

func TestLenexStopsWithoutService(t *testing.T) {
	fb := newFakeBackend(t)
	fb.fail = func(string, map[string]any) int { return -1 }
	_, err := ImportLenexFile(lenexExamples(t)+"/mdm25.lef", "T", nil, nil, allLenexFeatures, importModel.ImportSetting{}, nil)
	require.ErrorContains(t, err, "not reachable")
	assert.Less(t, len(fb.calls), 30)
}

// ranksOfEvent counts the starts with places and those with a certified result
func (fb *fakeBackend) ranksOfEvent(event float64) (withPlace int, certified int) {
	for _, s := range fb.starts {
		if s["event"] != event || s["certified"] != true {
			continue
		}
		certified++
		if len(ranksOf(s)) > 0 || s["rank"] != nil && s["rank"] != 0.0 {
			withPlace++
		}
	}
	return
}

func TestLenexRunningEventHasNoPlaces(t *testing.T) {
	// heat 1 is swum, heat 2 not yet
	running := `<LENEX version="3.0"><MEETS><MEET name="T"><AGEDATE type="YEAR" value="2025-01-01" /><SESSIONS><SESSION number="1" date="2025-12-13"><EVENTS>
		<EVENT eventid="1" number="1" gender="F"><SWIMSTYLE stroke="FREE" relaycount="1" distance="50" />
			<AGEGROUPS><AGEGROUP agegroupid="1" agemax="-1" agemin="-1" name="Offen"><RANKINGS><RANKING place="1" resultid="100" /></RANKINGS></AGEGROUP></AGEGROUPS>
			<HEATS><HEAT heatid="11" number="1" /></HEATS></EVENT>
		<EVENT eventid="2" number="2" gender="F"><SWIMSTYLE stroke="BACK" relaycount="1" distance="50" />
			<AGEGROUPS><AGEGROUP agegroupid="1" agemax="-1" agemin="-1" name="Offen"><RANKINGS><RANKING place="1" resultid="101" /></RANKINGS></AGEGROUP></AGEGROUPS>
			<HEATS><HEAT heatid="21" number="1" /><HEAT heatid="22" number="2" /></HEATS></EVENT>
		<EVENT eventid="3" number="3" gender="F"><SWIMSTYLE stroke="FLY" relaycount="1" distance="50" /><HEATS><HEAT heatid="31" number="1" /></HEATS></EVENT>
		</EVENTS></SESSION></SESSIONS><CLUBS><CLUB name="V" code="1"><ATHLETES>
		<ATHLETE birthdate="2012-01-01" gender="F" lastname="A" firstname="A"><ENTRIES><ENTRY eventid="1" heatid="11" lane="1" /><ENTRY eventid="2" heatid="21" lane="1" /><ENTRY eventid="3" heatid="31" lane="1" /></ENTRIES>
			<RESULTS><RESULT resultid="100" eventid="1" swimtime="00:00:34.10" lane="1" heatid="11" /><RESULT resultid="101" eventid="2" swimtime="00:00:34.10" lane="1" heatid="21" /><RESULT resultid="103" eventid="3" status="WDR" lane="1" heatid="31" /></RESULTS></ATHLETE>
		<ATHLETE birthdate="2012-01-01" gender="F" lastname="B" firstname="B"><ENTRIES><ENTRY eventid="2" heatid="22" lane="1" /></ENTRIES>RESULT_B</ATHLETE>
		</ATHLETES></CLUB></CLUBS></MEET></MEETS></LENEX>`

	fb := newFakeBackend(t)
	_, err := importLenex(t, strings.Replace(running, "RESULT_B", "", 1))
	require.NoError(t, err)
	places, certified := fb.ranksOfEvent(1)
	assert.Equal(t, []int{1, 1}, []int{places, certified}, "finished event keeps its places")
	places, certified = fb.ranksOfEvent(2)
	assert.Equal(t, []int{0, 1}, []int{places, certified}, "running event: time without place")

	fb = newFakeBackend(t)
	_, err = importLenex(t, strings.Replace(running, "RESULT_B", `<RESULTS><RESULT resultid="102" eventid="2" status="DNS" lane="1" heatid="22" /></RESULTS>`, 1))
	require.NoError(t, err)
	places, _ = fb.ranksOfEvent(2)
	assert.Equal(t, 1, places, "the last heat didn't start, the event is over")
}

func TestRunningLenexEvents(t *testing.T) {
	event := func(id int, heats ...int) elements.Event {
		e := elements.Event{EventId: id}
		for i, h := range heats {
			e.Heats = append(e.Heats, elements.Heat{HeatId: h, Number: i + 1})
		}
		return e
	}
	meet := func(entries []int, results []int, withdrawn ...int) elements.Meet {
		var a elements.Athlete
		for _, h := range entries {
			a.Entries = append(a.Entries, elements.Entry{HeatId: h})
		}
		for _, h := range results {
			r := elements.Result{HeatId: h}
			r.SwimTime.Duration = 30e9
			a.Results = append(a.Results, r)
		}
		for _, h := range withdrawn {
			a.Results = append(a.Results, elements.Result{HeatId: h, Status: enums.ResultStatusWDR})
		}
		return elements.Meet{
			Sessions: []elements.Session{{Events: []elements.Event{event(1, 11, 12), event(2, 21, 22), event(3, 31)}}},
			Clubs:    []elements.Club{{Athletes: []elements.Athlete{a}}},
		}
	}
	all := []int{11, 12, 21, 22, 31}

	assert.Empty(t, runningLenexEvents(meet(all, all)))
	assert.Equal(t, map[int]bool{2: true, 3: true}, runningLenexEvents(meet(all, []int{11, 12, 21})))
	assert.Equal(t, map[int]bool{3: true}, runningLenexEvents(meet(all, []int{11, 12, 21, 22})))
	assert.Empty(t, runningLenexEvents(meet(all, []int{11, 21, 22, 31})), "heat 12 without results, but the program went on")
	assert.Equal(t, map[int]bool{2: true}, runningLenexEvents(meet(all, []int{11, 12, 21}, 31)), "early withdrawal of event 3")
	assert.Equal(t, map[int]bool{2: true, 3: true}, runningLenexEvents(meet(nil, []int{11, 12, 21})), "file without entries")
	assert.Empty(t, runningLenexEvents(meet([]int{11, 12, 21}, []int{11, 12, 21})), "empty heats don't matter")
}

func TestImportCertificates(t *testing.T) {
	fb := newFakeBackend(t)
	_ = fb
	root := t.TempDir()
	oldRoot, oldName := certificateRoot, certificateName
	t.Cleanup(func() { certificateRoot, certificateName = oldRoot, oldName })
	certificateRoot = root + "/"
	certificateName = func(string, string) (string, error) { return "Urkunde", nil }

	_, err := ImportCertificates("missing", "T", importModel.ImportCertificateSettings{})
	require.Error(t, err)

	pages := filepath.Join(root, "certs", "urkunden")
	require.NoError(t, os.MkdirAll(pages, 0o755))
	page, err := os.ReadFile("../assets/certs/urk002.pdf")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(pages, "1.pdf"), []byte("not a pdf"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pages, "2.pdf"), page, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pages, "3.pdf"), page[:len(page)/2], 0o600))

	stats, err := ImportCertificates("certs", "T", importModel.ImportCertificateSettings{})
	require.NoError(t, err)
	assert.Equal(t, 2, stats.Failed, "the two damaged files")
	assert.Zero(t, stats.Amount, "no athletes in the meeting")
}

func TestImportCertificatePage(t *testing.T) {
	fb := newFakeBackend(t)
	oldRoot, oldName := certificateRoot, certificateName
	t.Cleanup(func() { certificateRoot, certificateName = oldRoot, oldName })
	certificateRoot = "../assets/"
	athletes := []athleteapi.Athlete{{Identifier: "0123456789abcdef01234567", Alias: []string{""}}}

	certificateName = func(string, string) (string, error) { return "", errors.New("no credit") }
	_, err := importCertificatePage("certs", "urk002.pdf", "T", athletes, importModel.ImportCertificateSettings{})
	require.ErrorContains(t, err, "no credit")

	certificateName = func(string, string) (string, error) { return "Urkunde", nil }
	imported, err := importCertificatePage("certs", "urk002.pdf", "T", athletes, importModel.ImportCertificateSettings{})
	require.NoError(t, err)
	assert.True(t, imported)
	last := fb.calls[len(fb.calls)-1]
	assert.Equal(t, "certs/urk002.pdf", last.body["path"])
}
