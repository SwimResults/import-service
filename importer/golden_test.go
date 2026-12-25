package importer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	importModel "github.com/swimresults/import-service/model"
)

// goldenSummary describes everything an import sent to the other services: the number of calls and a checksum. The real
// files contain names of swimmers, so the data itself isn't written down here.
func (fb *fakeBackend) goldenSummary(t *testing.T) string {
	t.Helper()
	counts := map[string]int{}
	lines := make([]string, 0, len(fb.calls))
	for _, call := range fb.calls {
		counts[call.path]++
		b, err := json.Marshal(call.body) // map keys are sorted
		require.NoError(t, err)
		lines = append(lines, call.path+" "+string(b))
	}
	sort.Strings(lines) // Lenex athletes are imported in parallel, so the order differs
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))

	paths := make([]string, 0, len(counts))
	for path := range counts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var out strings.Builder
	for _, path := range paths {
		fmt.Fprintf(&out, "%s %d, ", path, counts[path])
	}
	return out.String() + hex.EncodeToString(sum[:8])
}

// lenexExamples is the folder with the real files that come with the Lenex parser
func lenexExamples(t *testing.T) string {
	t.Helper()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/konrad2002/lenexparser").Output()
	require.NoError(t, err)
	return filepath.Join(strings.TrimSpace(string(dir)), "assets")
}

// TestGolden imports complete real files and compares all requests with the state before the change. If a change is
// intended, run it with GOLDEN=print and take over the new lines after checking them.
func TestGolden(t *testing.T) {
	allFeatures := []string{"event", "age_group", "heat", "start", "result", "disqualification"}
	settings := importModel.ImportSetting{TimeZone: "Europe/Berlin"}

	examples := lenexExamples(t)

	// some times are sent in the zone of the machine
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	oldLocal := time.Local
	time.Local = berlin
	t.Cleanup(func() { time.Local = oldLocal })

	imports := map[string]func() (*importModel.ImportFileStats, error){
		"dsv definition 2022": func() (*importModel.ImportFileStats, error) {
			return ImportDsvDefinitionFile("../assets/2022-12-04-Marienbe-Wk.dsv6", "T", nil, nil)
		},
		"dsv definition 2023": func() (*importModel.ImportFileStats, error) {
			return ImportDsvDefinitionFile("../assets/2023-12-10-Marienbe-Wk.dsv7", "T", nil, nil)
		},
		"dsv definition some events": func() (*importModel.ImportFileStats, error) {
			return ImportDsvDefinitionFile("../assets/Definitionsdatei.dsv6", "T", []int{3}, []int{1, 2, 3})
		},
		"dsv results 2022": func() (*importModel.ImportFileStats, error) {
			return ImportDsvResultFile("../assets/2022-12-04-Marienbe-Pr.dsv6", "T", nil, nil)
		},
		"dsv results": func() (*importModel.ImportFileStats, error) {
			return ImportDsvResultFile("../assets/Ergebnisdatei.dsv6", "T", nil, nil)
		},
		"dsv results 7": func() (*importModel.ImportFileStats, error) {
			return ImportDsvResultFile("../assets/KKJS_Ergebnis.dsv7", "T", nil, nil)
		},
		"dsv results some events": func() (*importModel.ImportFileStats, error) {
			return ImportDsvResultFile("../assets/Ergebnisdatei.dsv6", "T", nil, []int{1, 2})
		},
		"lenex": func() (*importModel.ImportFileStats, error) {
			return ImportLenexFile("../assets/260419-Magdeburg-Pr.LEF", "T", nil, nil, allFeatures, settings, nil)
		},
		"lenex without results": func() (*importModel.ImportFileStats, error) {
			return ImportLenexFile("../assets/260419-Magdeburg-Pr.LEF", "T", nil, nil, []string{"event", "heat"}, settings, nil)
		},
		"lenex easywk with entries and results": func() (*importModel.ImportFileStats, error) {
			return ImportLenexFile(examples+"/iesc25.lef", "T", nil, nil, allFeatures, settings, nil)
		},
		"lenex easywk with finals": func() (*importModel.ImportFileStats, error) {
			return ImportLenexFile(examples+"/mdm25.lef", "T", nil, nil, allFeatures, settings, nil)
		},
		"lenex easywk results only": func() (*importModel.ImportFileStats, error) {
			return ImportLenexFile(examples+"/231209-Marienberg-PR.lef", "T", nil, nil, allFeatures, settings, nil)
		},
		"lenex splash entries": func() (*importModel.ImportFileStats, error) {
			return ImportLenexFile(examples+"/MeldungenStolle25.lef", "T", nil, nil, allFeatures, settings, nil)
		},
	}

	for name, run := range imports {
		t.Run(name, func(t *testing.T) {
			fb := newFakeBackend(t)
			stats, err := run()
			if os.Getenv("GOLDEN") == "print" {
				t.Logf("\nGOLDEN %q: %q,", name, fb.goldenSummary(t))
				require.NoError(t, err)
				return
			}
			require.NoError(t, err)
			require.Zero(t, stats.Failed)
			require.Equal(t, golden[name], fb.goldenSummary(t))
		})
	}
}

var golden = map[string]string{
	"dsv definition 2022":                   "/event/import 70, /ranking/import 230, bbd847d7093d74de",
	"dsv definition 2023":                   "/event/import 70, /ranking/import 230, ed9def2e60643b74",
	"dsv definition some events":            "/event/import 2, /ranking/import 230, 4c86fc958f911467",
	"dsv results 2022":                      "/athlete/import 1758, /disqualification/import 218, /ranking/import 230, /result/import 2709, /start/import 1826, /team/import 21, 33dfe752a2675c81",
	"dsv results 7":                         "/athlete/import 885, /disqualification/import 109, /ranking/import 141, /result/import 1093, /start/import 890, /team/import 17, e4e802bca21dc8b8",
	"dsv results":                           "/athlete/import 2308, /disqualification/import 163, /ranking/import 230, /result/import 3784, /start/import 2367, /team/import 38, ef53e7dcedefa952",
	"dsv results some events":               "/athlete/import 31, /ranking/import 7, /result/import 62, /start/import 31, /team/import 38, 49ae73ce7d5f7c7d",
	"lenex":                                 "/athlete/import 144, /disqualification/import 4, /event/import 2, /ranking/import 4, /result/import 30, /start/import 34, /team/import 26, dae662a36ff99693",
	"lenex easywk results only":             "/athlete/import 366, /disqualification/import 153, /event/import 70, /heat/import 495, /ranking/import 230, /result/import 3024, /start/import 1881, /team/import 27, a8d277ee115c3c3a",
	"lenex easywk with entries and results": "/athlete/import 444, /disqualification/import 193, /event/import 70, /heat/import 559, /ranking/import 230, /result/import 5553, /start/import 4296, /team/import 24, d2a3657d5e145783",
	"lenex easywk with finals":              "/athlete/import 170, /disqualification/import 45, /event/import 50, /heat/import 130, /ranking/import 203, /result/import 2494, /start/import 1796, /team/import 22, 28afe6043471ac12",
	"lenex splash entries":                  "/athlete/import 673, /event/import 36, /heat/import 502, /ranking/import 306, /result/import 3914, /start/import 3920, /team/import 66, 0d0ed3775eb44972",
	"lenex without results":                 "/athlete/import 144, /event/import 2, /ranking/import 4, /start/import 34, /team/import 26, 53235eb1bb9be821",
}
