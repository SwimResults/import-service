package importer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/konrad2002/dsvparser/model"
	"github.com/konrad2002/dsvparser/model/elements"
	"github.com/konrad2002/dsvparser/parser"
	importModel "github.com/swimresults/import-service/model"
	athleteModel "github.com/swimresults/swimresults-api/go/athleteapi"
	meetingModel "github.com/swimresults/swimresults-api/go/meetingapi"
	startModel "github.com/swimresults/swimresults-api/go/startapi"
)

// getFileReader reads an import file completely, from the web or, if it was uploaded, from disk.
func getFileReader(file string) (io.Reader, error) {
	if !isRemoteSource(file) {
		dat, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		return bytes.NewReader(dat), nil
	}

	req, err := http.NewRequest("GET", file, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT x.y; rv:10.0) Gecko/20100101 Firefox/10.0")

	resp, err := sourceClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("could not download %s: %s", file, resp.Status)
	}

	dat, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(dat), nil
}

func ImportDsvDefinitionFile(file string, meeting string, exclude []int, include []int) (*importModel.ImportFileStats, error) {
	return liveServices().importDsvDefinitionFile(file, meeting, exclude, include)
}

func (s services) importDsvDefinitionFile(file string, meeting string, exclude []int, include []int) (*importModel.ImportFileStats, error) {
	ec := s.ec

	var stats importModel.ImportFileStats

	buf, err1 := getFileReader(file)
	if err1 != nil {
		return nil, err1
	}

	r := parser.NewReader(buf)
	res, err := r.Read()
	if err != nil {
		return nil, err
	}

	def, ok := res.(*model.Wettkampfdefinitionsliste)
	if !ok {
		return &stats, errors.New("the file is not a DSV Wettkampfdefinitionsliste")
	}

	println("read definition")

	if err := s.importDsvRankings(def.Wertungen, meeting, func(event int) bool { return IsEventImportable(event, exclude, include) }, &stats); err != nil {
		return nil, err
	}

	eventOrdering := 1

	for _, dsvEvent := range def.Wettkaempfe {
		fmt.Printf("%d", dsvEvent.Wettkampfnummer)
		if !IsEventImportable(dsvEvent.Wettkampfnummer, exclude, include) {
			print(" => no import")
			continue
		}

		println("event loop")

		event := meetingModel.Event{
			Number:   dsvEvent.Wettkampfnummer,
			Distance: dsvEvent.Einzelstrecke,
			Meeting:  meeting,
			Ordering: eventOrdering,
		}

		eventOrdering++

		if dsvEvent.Geschlecht == 'W' {
			event.Gender = "FEMALE"
		}
		if dsvEvent.Geschlecht == 'M' {
			event.Gender = "MALE"
		}
		if dsvEvent.Geschlecht == 'D' || dsvEvent.Geschlecht == 'X' {
			event.Gender = "MIXED"
		}

		if dsvEvent.AnzahlStarter > 1 {
			event.RelayDistance = strconv.Itoa(dsvEvent.AnzahlStarter) + "x" + strconv.Itoa(dsvEvent.Einzelstrecke)
			event.Distance = dsvEvent.AnzahlStarter * dsvEvent.Einzelstrecke
		}

		styleString := string(dsvEvent.Technik)

		if dsvEvent.Ausuebung != "GL" {
			styleString += dsvEvent.Ausuebung
		}

		newEvent, created, err3 := ec.ImportEvent(event, styleString, dsvEvent.Abschnittsnummer)
		if err3 != nil {
			importFailed(&stats, fmt.Sprintf("event %d", dsvEvent.Wettkampfnummer), err3)
			if err := stats.Unreachable(); err != nil {
				return &stats, err
			}
			continue
		}

		if created {
			stats.Created.Events++
			print("(+) ")
		} else {
			print("( ) ")
		}
		println(newEvent.Number)

		stats.Count(func() { stats.Imported.Events++ })

	}

	return &stats, nil
}

func ImportDsvResultFile(file string, meeting string, exclude []int, include []int) (*importModel.ImportFileStats, error) {
	return liveServices().importDsvResultFile(file, meeting, exclude, include)
}

func (s services) importDsvResultFile(file string, meeting string, exclude []int, include []int) (*importModel.ImportFileStats, error) {
	sc, dc, ac, tc := s.sc, s.dc, s.ac, s.tc

	var stats importModel.ImportFileStats

	buf, err1 := getFileReader(file)
	if err1 != nil {
		return nil, err1
	}

	r := parser.NewReader(buf)
	res, err := r.Read()
	if err != nil {
		return &stats, err
	}

	erg, ok := res.(*model.Wettkampfergebnisliste)
	if !ok {
		return &stats, errors.New("the file is not a DSV Wettkampfergebnisliste")
	}

	var unusedEvents = make(map[int]bool)

	for _, dsvEvent := range erg.Wettkaempfe {
		if dsvEvent.Ausuebung != "GL" {
			unusedEvents[dsvEvent.Wettkampfnummer] = true
		} else {
			unusedEvents[dsvEvent.Wettkampfnummer] = false
		}
	}

	// RANKINGS (WERTUNGEN), so the ranks of the results can refer to them without a definition import
	importable := func(event int) bool {
		return !unusedEvents[event] && IsEventImportable(event, exclude, include)
	}
	if err := s.importDsvRankings(erg.Wertungen, meeting, importable, &stats); err != nil {
		return &stats, err
	}

	// TEAMS
	teamsByDsvId := map[int]athleteModel.Team{}
	teamsByName := map[string]athleteModel.Team{}
	for _, team := range erg.Vereine {
		team := athleteModel.Team{
			Name:    team.Vereinsbezeichnung,
			Country: team.FinaNationenkuerzel,
			DsvId:   team.Vereinskennzahl,
			StateId: team.Landesschwimmverband,
		}
		newTeam, created, err := tc.ImportTeam(team, meeting)
		if err != nil {
			importFailed(&stats, fmt.Sprintf("team '%s'", team.Name), err)
			if err := stats.Unreachable(); err != nil {
				return &stats, err
			}
			continue
		}
		cs := 'o'
		if created {
			cs = '+'
			stats.Created.Teams++
		}
		stats.Count(func() { stats.Imported.Teams++ })
		fmt.Printf("[ %c ] > id: %s, name: %s, part: %s\n", cs, newTeam.Identifier, newTeam.Name, newTeam.Participation)
		teamsByName[team.Name] = *newTeam
		if team.DsvId != 0 {
			teamsByDsvId[team.DsvId] = *newTeam
		}
	}

	fmt.Printf(" +==============================+ \n")

	// teamOf returns the imported club of a row
	teamOf := func(dsvId int, name string) athleteModel.Team {
		if team, found := teamsByName[name]; found {
			return team
		}
		return teamsByDsvId[dsvId]
	}

	var starts []startModel.Start

	// a swimmer has one PNERGEBNIS per WERTUNG of the event; the first row imports the start with its result, every
	// further row only adds its rank
	type resultKey struct{ event, athleteMeetingId int }
	importedResults := map[resultKey]startModel.Start{}

	for _, dsvResult := range erg.PNErgebnisse {

		if dsvResult.GrundDerNichtwertung == "AB" {
			continue
		}

		if unusedEvents[dsvResult.Wettkampfnummer] {
			continue
		}

		if !IsEventImportable(dsvResult.Wettkampfnummer, exclude, include) {
			continue
		}

		key := resultKey{dsvResult.Wettkampfnummer, dsvResult.VeranstaltungsIdSchwimmer}
		if first, found := importedResults[key]; found {
			rankStart := startModel.Start{
				Meeting:          meeting,
				Event:            dsvResult.Wettkampfnummer,
				Athlete:          first.Athlete,
				AthleteMeetingId: dsvResult.VeranstaltungsIdSchwimmer,
				AthleteName:      dsvResult.Name,
				AthleteYear:      dsvResult.Jahrgang,
				AthleteTeamName:  dsvResult.Verein,
				Ranks:            []startModel.Rank{dsvRank(dsvResult.WertungsID, dsvResult.Platz)},
			}
			if _, _, err := sc.ImportStart(rankStart); err != nil {
				importFailed(&stats, fmt.Sprintf("event %d, place of '%s'", dsvResult.Wettkampfnummer, dsvResult.Name), err)
				if err := stats.Unreachable(); err != nil {
					return &stats, err
				}
				continue
			}
			fmt.Printf("[ o ] > rank %d in wertung %d for start of '%s' in event %d\n", dsvResult.Platz, dsvResult.WertungsID, dsvResult.Name, dsvResult.Wettkampfnummer)
			continue
		}

		// ATHLETE
		athlete := athleteModel.Athlete{
			Name:   dsvResult.Name,
			Year:   dsvResult.Jahrgang,
			Gender: string(dsvResult.Geschlecht),
			DsvId:  dsvResult.DsvId,
			Team: athleteModel.Team{
				DsvId: dsvResult.Vereinskennzahl,
				Name:  dsvResult.Verein,
			},
		}

		if dsvResult.Geschlecht == 'W' {
			athlete.Gender = "FEMALE"
		}
		if dsvResult.Geschlecht == 'M' {
			athlete.Gender = "MALE"
		}
		if dsvResult.Geschlecht == 'D' || dsvResult.Geschlecht == 'X' {
			athlete.Gender = "MIXED"
		}

		newAthlete, created, err := ac.ImportAthlete(athlete, meeting)
		if err != nil {
			importFailed(&stats, fmt.Sprintf("event %d, athlete '%s'", dsvResult.Wettkampfnummer, dsvResult.Name), err)
			if err := stats.Unreachable(); err != nil {
				return &stats, err
			}
			continue
		}
		cs := 'o'
		if created {
			cs = '+'
			stats.Created.Athletes++
		}
		stats.Count(func() { stats.Imported.Athletes++ })
		fmt.Printf("[ %c ] > id: %s, name: %s, part: %s\n", cs, newAthlete.Identifier, newAthlete.Name, newAthlete.Participation)

		// RESULT
		result := startModel.Result{
			Time:       dsvResult.Endzeit.Duration(),
			ResultType: "result_list",
		}

		// the club of the file, the athlete may have changed to another one since then
		teamId := teamOf(dsvResult.Vereinskennzahl, dsvResult.Verein).Identifier
		if isZeroID(teamId) {
			teamId = newAthlete.Team.Identifier
		}

		start := startModel.Start{
			Meeting:          meeting,
			Event:            dsvResult.Wettkampfnummer,
			Athlete:          newAthlete.Identifier,
			AthleteMeetingId: dsvResult.VeranstaltungsIdSchwimmer,
			AthleteName:      dsvResult.Name,
			AthleteYear:      dsvResult.Jahrgang,
			AthleteTeam:      teamId,
			AthleteTeamName:  dsvResult.Verein,
			Rank:             dsvResult.Platz,
			Ranks:            []startModel.Rank{dsvRank(dsvResult.WertungsID, dsvResult.Platz)},
			Certified:        true,
		}
		newStart, c, err2 := sc.ImportStart(start)
		if err2 != nil {
			importFailed(&stats, fmt.Sprintf("event %d, start of '%s'", dsvResult.Wettkampfnummer, dsvResult.Name), err2)
			if err := stats.Unreachable(); err != nil {
				return &stats, err
			}
			continue
		}
		if c {
			stats.Created.Starts++
			fmt.Printf("[ ! ] start has been created: id: '%s'; event: '%d', athlete: '%s'", newStart.Identifier, newStart.Event, newStart.AthleteName)
		}
		stats.Count(func() { stats.Imported.Starts++ })

		starts = append(starts, *newStart)
		importedResults[key] = *newStart

		if dsvResult.GrundDerNichtwertung != "" {
			disqualification, created, err4 := dc.ImportDisqualification(start, dsvResult.Disqualifikationsbemerkung, dsvDisqualificationType(dsvResult.GrundDerNichtwertung), time.UnixMicro(0))
			if err4 != nil {
				importFailed(&stats, fmt.Sprintf("event %d, disqualification of '%s'", dsvResult.Wettkampfnummer, dsvResult.Name), err4)
				if err := stats.Unreachable(); err != nil {
					return &stats, err
				}
				continue
			}
			cs := 'o'
			if created {
				cs = '+'
				stats.Created.Disqualifications++
			}
			stats.Count(func() { stats.Imported.Disqualifications++ })
			fmt.Printf("[ %c ] > id: %s, type: %s, reason: %s\n", cs, disqualification.Identifier, disqualification.Type, disqualification.Reason)
		} else {
			_, _, err3 := sc.ImportResult(start, result)
			if err3 != nil {
				importFailed(&stats, fmt.Sprintf("event %d, time of '%s'", dsvResult.Wettkampfnummer, dsvResult.Name), err3)
				if err := stats.Unreachable(); err != nil {
					return &stats, err
				}
				continue
			}
			stats.Created.Results++
			stats.Count(func() { stats.Imported.Results++ })
		}

	}

	for _, dsvLap := range erg.PNZwischenzeiten {
		if unusedEvents[dsvLap.Wettkampfnummer] {
			continue
		}

		if !IsEventImportable(dsvLap.Wettkampfnummer, exclude, include) {
			continue
		}

		// LAP Result
		lapResult := startModel.Result{
			Time:       dsvLap.Zwischenzeit.Duration(),
			ResultType: "lap",
			LapMeters:  dsvLap.Distanz,
		}

		var lapStart startModel.Start

		found := false
		for _, start := range starts {
			if start.AthleteMeetingId == dsvLap.VeranstaltungsIdSchwimmer && start.Event == dsvLap.Wettkampfnummer {
				lapStart = start
				found = true
				break
			}
		}

		if found {
			_, _, err3 := sc.ImportResult(lapStart, lapResult)
			if err3 != nil {
				importFailed(&stats, fmt.Sprintf("event %d, split time of '%s' at %d m", dsvLap.Wettkampfnummer, lapStart.AthleteName, dsvLap.Distanz), err3)
				if err := stats.Unreachable(); err != nil {
					return &stats, err
				}
				continue
			}
			stats.Created.Results++
			stats.Count(func() { stats.Imported.Results++ })
		}
	}

	// RELAYS
	type relayKey struct{ event, relayId int }
	relayStarts := map[relayKey]startModel.Start{}

	for _, dsvRelay := range erg.STErgebnis {
		if dsvRelay.GrundDerNichtwertung == "AB" {
			continue
		}

		if unusedEvents[dsvRelay.Wettkampfnummer] {
			continue
		}

		if !IsEventImportable(dsvRelay.Wettkampfnummer, exclude, include) {
			continue
		}

		key := relayKey{dsvRelay.Wettkampfnummer, dsvRelay.VeranstaltungsIdStaffel}
		if first, found := relayStarts[key]; found {
			// further WERTUNG of an imported relay: only add its rank
			rankStart := first
			rankStart.Ranks = []startModel.Rank{dsvRank(dsvRelay.WertungsID, dsvRelay.Platz)}
			rankStart.Rank = 0
			if _, _, err := sc.ImportStart(rankStart); err != nil {
				importFailed(&stats, fmt.Sprintf("event %d, place of relay '%s' (%s)", first.Event, first.AthleteName, first.AthleteTeamName), err)
				if err := stats.Unreachable(); err != nil {
					return &stats, err
				}
			}
			continue
		}

		team := teamOf(dsvRelay.Vereinskennzahl, dsvRelay.Verein)

		start := startModel.Start{
			Meeting:          meeting,
			Event:            dsvRelay.Wettkampfnummer,
			AthleteMeetingId: dsvRelay.VeranstaltungsIdStaffel,
			AthleteName:      relayName(dsvRelay.NummerDerMannschaft),
			AthleteTeam:      team.Identifier,
			AthleteTeamName:  dsvRelay.Verein,
			Rank:             dsvRelay.Platz,
			Ranks:            []startModel.Rank{dsvRank(dsvRelay.WertungsID, dsvRelay.Platz)},
			Certified:        true,
			IsRelay:          true,
		}
		newStart, c, err := sc.ImportStart(start)
		if err != nil {
			importFailed(&stats, fmt.Sprintf("event %d, relay '%s' (%s)", start.Event, start.AthleteName, start.AthleteTeamName), err)
			if err := stats.Unreachable(); err != nil {
				return &stats, err
			}
			continue
		}
		if c {
			stats.Created.Starts++
			fmt.Printf("[ ! ] relay start has been created: id: '%s'; event: '%d', relay: '%s' (%s)\n", newStart.Identifier, newStart.Event, newStart.AthleteName, newStart.AthleteTeamName)
		}
		stats.Count(func() { stats.Imported.Starts++ })

		relayStarts[key] = *newStart

		if dsvRelay.GrundDerNichtwertung != "" {
			disqualification, created, err := dc.ImportDisqualification(*newStart, dsvRelay.Disqualifikationsbemerkung, dsvDisqualificationType(dsvRelay.GrundDerNichtwertung), time.UnixMicro(0))
			if err != nil {
				importFailed(&stats, fmt.Sprintf("event %d, disqualification of relay '%s' (%s)", start.Event, start.AthleteName, start.AthleteTeamName), err)
				if err := stats.Unreachable(); err != nil {
					return &stats, err
				}
				continue
			}
			if created {
				stats.Created.Disqualifications++
			}
			stats.Count(func() { stats.Imported.Disqualifications++ })
			fmt.Printf("[ o ] > relay disqualification id: %s, type: %s, reason: %s\n", disqualification.Identifier, disqualification.Type, disqualification.Reason)
		} else {
			_, _, err = sc.ImportResult(*newStart, startModel.Result{
				Time:       dsvRelay.Endzeit.Duration(),
				ResultType: "result_list",
			})
			if err != nil {
				importFailed(&stats, fmt.Sprintf("event %d, time of relay '%s' (%s)", start.Event, start.AthleteName, start.AthleteTeamName), err)
				if err := stats.Unreachable(); err != nil {
					return &stats, err
				}
				continue
			}
			stats.Created.Results++
			stats.Count(func() { stats.Imported.Results++ })
		}
	}

	for _, dsvLap := range erg.STZwischenzeit {
		relayStart, found := relayStarts[relayKey{dsvLap.Wettkampfnummer, dsvLap.VeranstaltungsIdStaffel}]
		if !found {
			continue
		}

		_, _, err := sc.ImportResult(relayStart, startModel.Result{
			Time:       dsvLap.Zwischenzeit.Duration(),
			ResultType: "lap",
			LapMeters:  dsvLap.Distanz,
		})
		if err != nil {
			importFailed(&stats, fmt.Sprintf("event %d, split time of relay '%s' (%s) at %d m", dsvLap.Wettkampfnummer, relayStart.AthleteName, relayStart.AthleteTeamName, dsvLap.Distanz), err)
			if err := stats.Unreachable(); err != nil {
				return &stats, err
			}
			continue
		}
		stats.Created.Results++
		stats.Count(func() { stats.Imported.Results++ })
	}

	return &stats, nil

}

// importDsvRankings imports the WERTUNGen of the events accepted by importable as rankings, with their position
// within the event as ordering
func (s services) importDsvRankings(wertungen []elements.Wertung, meeting string, importable func(event int) bool, stats *importModel.ImportFileStats) error {
	ordering := map[int]int{}
	for _, dsvRanking := range wertungen {
		if !importable(dsvRanking.Wettkampfnummer) {
			continue
		}
		ordering[dsvRanking.Wettkampfnummer]++

		newRanking, created, err := s.rc.ImportRanking(dsvRankingModel(dsvRanking, meeting, ordering[dsvRanking.Wettkampfnummer]))
		if err != nil {
			importFailed(stats, fmt.Sprintf("event %d, age group '%s'", dsvRanking.Wettkampfnummer, dsvRanking.Wertungsname), err)
			if err := stats.Unreachable(); err != nil {
				return err
			}
			continue
		}

		if created {
			stats.Created.AgeGroups++
			print("(+) ")
		} else {
			print("( ) ")
		}
		println(newRanking.Name)

		stats.Count(func() { stats.Imported.AgeGroups++ })
	}
	return nil
}

// dsvRankingModel maps a WERTUNG to a ranking
//
//	WERTUNG: 25;V;27006;JG;0;2004;W;Jahrgänge 2004 und älter;
//	WERTUNG: 25;V;27005;JG;2005;2006;W;Jahrgänge 2005/2006;
func dsvRankingModel(dsvRanking elements.Wertung, meeting string, ordering int) startModel.Ranking {
	ranking := startModel.Ranking{
		Meeting:  meeting,
		Event:    dsvRanking.Wettkampfnummer,
		MinAge:   dsvRanking.MaximalJahrgang, // highest year (2006) == youngest, or 0 for all younger
		MaxAge:   dsvRanking.MindestJahrgang, // lowest year (2005) == oldest, or 0 for open class
		IsYear:   true,
		Name:     dsvRanking.Wertungsname,
		DsvId:    strconv.Itoa(dsvRanking.WertungsID),
		Ordering: ordering,
		Gender:   "UNSET",
	}

	switch dsvRanking.Geschlecht {
	case 'W':
		ranking.Gender = "FEMALE"
	case 'M':
		ranking.Gender = "MALE"
	case 'D', 'X':
		ranking.Gender = "MIXED"
	}
	return ranking
}

// dsvRank is the place of a result row in its WERTUNG; rows without place (disqualified, …) get 0
func dsvRank(wertungsId int, platz int) startModel.Rank {
	if platz < 0 {
		platz = 0
	}
	return startModel.Rank{
		Rank:    platz,
		Ranking: startModel.Ranking{DsvId: strconv.Itoa(wertungsId)},
	}
}

// dsvDisqualificationType maps the DSV "Grund der Nichtwertung" to a disqualification type
func dsvDisqualificationType(reason string) string {
	switch reason {
	case "NA":
		return "dns"
	case "AU":
		return "dnf"
	case "ZU":
		return "time"
	}
	return "disqualified"
}
