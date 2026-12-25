package importer

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every start belongs to the club of the file, not to the current club of the athlete.
func TestDsvStartHasClubOfFile(t *testing.T) {
	fb := newFakeBackend(t)
	_, err := ImportDsvResultFile("../assets/KKJS_Ergebnis.dsv7", "T", nil, nil)
	require.NoError(t, err)

	// the fake backend gives ids by content, so the clubs can be asked again
	ids := map[string]string{}
	for _, call := range fb.calls {
		if call.path != "/team/import" {
			continue
		}
		id := contentId(call.body["team"].(map[string]any))
		ids[call.body["team"].(map[string]any)["name"].(string)] = id
	}
	checked := 0
	for _, start := range fb.starts {
		if start["certified"] == true {
			assert.Equal(t, ids[start["athlete_team_name"].(string)], start["athlete_team"], start["athlete_team_name"])
			checked++
		}
	}
	assert.Positive(t, checked)
}
