package importer

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	importModel "github.com/swimresults/import-service/model"
)

func (fb *fakeBackend) rankingsOf(event float64) []map[string]any {
	var rankings []map[string]any
	for _, r := range fb.rankings {
		if r["event"] == event {
			rankings = append(rankings, r)
		}
	}
	return rankings
}

func ranksOf(start map[string]any) []map[string]any {
	var ranks []map[string]any
	list, _ := start["ranks"].([]any)
	for _, r := range list {
		ranks = append(ranks, r.(map[string]any))
	}
	return ranks
}

// Marienbe 2022, event 223 (50 m Rücken weiblich, A-Finale) has the WERTUNGen "2009 und älter" (56002) and
// "Juniorenwertung" (56001); Doksanská is 4th in the first and 1st in the second.
func TestImportDsvResultFile_AllWertungen(t *testing.T) {
	fb := newFakeBackend(t)

	_, err := ImportDsvResultFile("../assets/2022-12-04-Marienbe-Pr.dsv6", "TEST22", nil, []int{223})
	require.NoError(t, err)

	rankings := fb.rankingsOf(223)
	require.Len(t, rankings, 2, "the result file imports its WERTUNGen")
	assert.Equal(t, "2009 und älter", rankings[0]["name"])
	assert.Equal(t, "56002", rankings[0]["dsv_id"])
	assert.Equal(t, float64(1), rankings[0]["ordering"])
	assert.Equal(t, "2009", rankings[0]["min_age"])
	assert.Equal(t, "0", rankings[0]["max_age"])
	assert.Equal(t, "Juniorenwertung", rankings[1]["name"])
	assert.Equal(t, float64(2), rankings[1]["ordering"])
	assert.Equal(t, "2009", rankings[1]["min_age"])
	assert.Equal(t, "2006", rankings[1]["max_age"])
	assert.Equal(t, "FEMALE", rankings[1]["gender"])

	places := map[string]float64{}
	for _, s := range fb.starts {
		if s["athlete_meeting_id"] != float64(366) {
			continue
		}
		for _, r := range ranksOf(s) {
			places[r["ranking"].(map[string]any)["dsv_id"].(string)] = r["rank"].(float64)
		}
	}
	assert.Equal(t, map[string]float64{"56002": 4, "56001": 1}, places)

	// the time is imported once per start, not once per WERTUNG
	assert.Equal(t, map[string]float64{"result_list": 31070000000}, fb.resultsFor(223, "Doksanská, Anezka", "TJ Slávie Chomutov, z.s."))
	resultImports := 0
	for _, r := range fb.results {
		if r["start"].(map[string]any)["athlete_meeting_id"] == float64(366) {
			resultImports++
		}
	}
	assert.Equal(t, 1, resultImports)
}

// BGF26 (CPS-SCHWIMM): event 121 has two unnamed AGEGROUPs, "11 and older" and "11 to 15"; withdrawn results are
// listed with place -1.
func TestImportLenexFile_MultipleRanks(t *testing.T) {
	fb := newFakeBackend(t)

	features := []string{"event", "heat", "result", "disqualification"}
	_, err := ImportLenexFile("../assets/260419-Magdeburg-Pr.LEF", "TEST26", nil, []int{121}, features,
		importModel.ImportSetting{TimeZone: "Europe/Berlin"}, nil)
	require.NoError(t, err)

	rankings := fb.rankingsOf(121)
	require.Len(t, rankings, 2)
	assert.Equal(t, "1", rankings[0]["lenex_id"])
	assert.Equal(t, float64(1), rankings[0]["ordering"])
	assert.Equal(t, "2015", rankings[0]["min_age"])
	assert.Equal(t, "0", rankings[0]["max_age"])
	assert.Equal(t, "2", rankings[1]["lenex_id"])
	assert.Equal(t, float64(2), rankings[1]["ordering"])
	assert.Equal(t, "2011", rankings[1]["max_age"])
	open, youth := rankings[0]["_id"], rankings[1]["_id"]

	var resultStarts, twoRanks, withoutPlace int
	for _, s := range fb.starts {
		if s["event"] != float64(121) || s["certified"] != true {
			continue
		}
		resultStarts++
		ranks := ranksOf(s)
		if len(ranks) == 2 {
			twoRanks++
			assert.Equal(t, open, ranks[0]["ranking_id"])
			assert.Equal(t, youth, ranks[1]["ranking_id"])
		}
		if _, hasRank := s["rank"]; !hasRank {
			withoutPlace++
			for _, r := range ranks {
				assert.Equal(t, float64(0), r["rank"], "withdrawn: in the ranking without a place")
			}
		}
		if s["athlete_name"] == "Brügmann" || s["athlete_name"] == "Lena Brügmann" {
			assert.Equal(t, float64(1), s["rank"])
		}
	}
	assert.Equal(t, 19, resultStarts)
	assert.Equal(t, 17, twoRanks)
	assert.Equal(t, 3, withoutPlace)
}
