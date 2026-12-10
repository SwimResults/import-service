package importer

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/konrad2002/dsvparser/model"
	"github.com/konrad2002/dsvparser/parser"
	importModel "github.com/swimresults/import-service/model"
	athleteModel "github.com/swimresults/swimresults-api/go/athleteapi"
	meetingModel "github.com/swimresults/swimresults-api/go/meetingapi"
	startModel "github.com/swimresults/swimresults-api/go/startapi"
)

func getFileReader(file string) (io.Reader, error) {
	var r io.Reader

	if strings.Contains(file, "http") {
		// get file content from url
		req, err := http.NewRequest("GET", file, nil)
		if err != nil {
			return nil, err
		}

		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT x.y; rv:10.0) Gecko/20100101 Firefox/10.0")
		client := &http.Client{}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}

		r = resp.Body
	} else {
		// get file content from local file
		dat, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}

		r = bytes.NewBuffer(dat)
	}

	return r, nil
}

func ImportDsvDefinitionFile(file string, meeting string, exclude []int, include []int) (*importModel.ImportFileStats, error) {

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

	def := res.(*model.Wettkampfdefinitionsliste)

	println("read definition")

	for _, dsvRanking := range def.Wertungen {
		ranking := startModel.Ranking{
			// WERTUNG: 25;V;27006;JG;0;2004;W;Jahrgänge 2004 und älter;
			// WERTUNG: 25;V;27005;JG;2005;2006;W;Jahrgänge 2005/2006;
			Meeting: meeting,
			Event:   dsvRanking.Wettkampfnummer,
			MinAge:  dsvRanking.MaximalJahrgang, // lowest year (2005) == oldest age, or 0 for open class
			MaxAge:  dsvRanking.MindestJahrgang, // highest year (2006) == youngest age, or 0 for all younger
			IsYear:  true,
			Name:    dsvRanking.Wertungsname,
			DsvId:   strconv.Itoa(dsvRanking.WertungsID),
		}

		if dsvRanking.Geschlecht == 'W' {
			ranking.Gender = "FEMALE"
		}
		if dsvRanking.Geschlecht == 'M' {
			ranking.Gender = "MALE"
		}
		if dsvRanking.Geschlecht == 'D' || dsvRanking.Geschlecht == 'X' {
			ranking.Gender = "MIXED"
		}

		newRanking, created, err5 := rc.ImportRanking(ranking)
		if err5 != nil {
			return nil, err5
		}

		if created {
			stats.Created.AgeGroups++
			print("(+) ")
		} else {
			print("( ) ")
		}
		println(newRanking)

		stats.Imported.AgeGroups++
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
			return nil, err3
		}

		if created {
			stats.Created.Events++
			print("(+) ")
		} else {
			print("( ) ")
		}
		println(newEvent.Number)

		stats.Imported.Events++

	}

	return &stats, nil
}

func ImportDsvResultFile(file string, meeting string, exclude []int, include []int) (*importModel.ImportFileStats, error) {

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

	erg := res.(*model.Wettkampfergebnisliste)

	var unusedEvents = make(map[int]bool)

	for _, dsvEvent := range erg.Wettkaempfe {
		if dsvEvent.Ausuebung != "GL" {
			unusedEvents[dsvEvent.Wettkampfnummer] = true
		} else {
			unusedEvents[dsvEvent.Wettkampfnummer] = false
		}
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
			return &stats, err
		}
		cs := 'o'
		if created {
			cs = '+'
			stats.Created.Teams++
		}
		stats.Imported.Teams++
		fmt.Printf("[ %c ] > id: %s, name: %s, part: %s\n", cs, newTeam.Identifier, newTeam.Name, newTeam.Participation)
		teamsByName[team.Name] = *newTeam
		if team.DsvId != 0 {
			teamsByDsvId[team.DsvId] = *newTeam
		}
	}

	fmt.Printf(" +==============================+ \n")

	var starts []startModel.Start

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
			return &stats, err
		}
		cs := 'o'
		if created {
			cs = '+'
			stats.Created.Athletes++
		}
		stats.Imported.Athletes++
		fmt.Printf("[ %c ] > id: %s, name: %s, part: %s\n", cs, newAthlete.Identifier, newAthlete.Name, newAthlete.Participation)

		// RESULT
		result := startModel.Result{
			Time:       dsvResult.Endzeit.Duration(),
			ResultType: "result_list",
		}

		start := startModel.Start{
			Meeting:          meeting,
			Event:            dsvResult.Wettkampfnummer,
			Athlete:          newAthlete.Identifier,
			AthleteMeetingId: dsvResult.VeranstaltungsIdSchwimmer,
			AthleteName:      dsvResult.Name,
			AthleteYear:      dsvResult.Jahrgang,
			AthleteTeam:      newAthlete.Team.Identifier,
			AthleteTeamName:  dsvResult.Verein,
			Rank:             dsvResult.Platz,
			Certified:        true,
		}
		newStart, c, err2 := sc.ImportStart(start)
		if err2 != nil {
			return &stats, err2
		}
		if c {
			stats.Created.Starts++
			fmt.Printf("[ ! ] start has been created: id: '%s'; event: '%d', athlete: '%s'", newStart.Identifier, newStart.Event, newStart.AthleteName)
		}
		stats.Imported.Starts++

		starts = append(starts, *newStart)

		if dsvResult.GrundDerNichtwertung != "" {
			disqualification, created, err4 := dc.ImportDisqualification(start, dsvResult.Disqualifikationsbemerkung, dsvDisqualificationType(dsvResult.GrundDerNichtwertung), time.UnixMicro(0))
			if err4 != nil {
				return &stats, err4
			}
			cs := 'o'
			if created {
				cs = '+'
				stats.Created.Disqualifications++
			}
			stats.Imported.Disqualifications++
			fmt.Printf("[ %c ] > id: %s, type: %s, reason: %s\n", cs, disqualification.Identifier, disqualification.Type, disqualification.Reason)
		} else {
			_, _, err3 := sc.ImportResult(start, result)
			if err3 != nil {
				return &stats, err3
			}
			stats.Created.Results++
			stats.Imported.Results++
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
				return &stats, err3
			}
			stats.Created.Results++
			stats.Imported.Results++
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

		team, found := teamsByDsvId[dsvRelay.Vereinskennzahl]
		if !found || dsvRelay.Vereinskennzahl == 0 {
			team = teamsByName[dsvRelay.Verein]
		}

		start := startModel.Start{
			Meeting:          meeting,
			Event:            dsvRelay.Wettkampfnummer,
			AthleteMeetingId: dsvRelay.VeranstaltungsIdStaffel,
			AthleteName:      relayName(dsvRelay.NummerDerMannschaft),
			AthleteTeam:      team.Identifier,
			AthleteTeamName:  dsvRelay.Verein,
			Rank:             dsvRelay.Platz,
			Certified:        true,
			IsRelay:          true,
		}
		newStart, c, err := sc.ImportStart(start)
		if err != nil {
			return &stats, err
		}
		if c {
			stats.Created.Starts++
			fmt.Printf("[ ! ] relay start has been created: id: '%s'; event: '%d', relay: '%s' (%s)\n", newStart.Identifier, newStart.Event, newStart.AthleteName, newStart.AthleteTeamName)
		}
		stats.Imported.Starts++

		relayStarts[relayKey{dsvRelay.Wettkampfnummer, dsvRelay.VeranstaltungsIdStaffel}] = *newStart

		if dsvRelay.GrundDerNichtwertung != "" {
			disqualification, created, err := dc.ImportDisqualification(*newStart, dsvRelay.Disqualifikationsbemerkung, dsvDisqualificationType(dsvRelay.GrundDerNichtwertung), time.UnixMicro(0))
			if err != nil {
				return &stats, err
			}
			if created {
				stats.Created.Disqualifications++
			}
			stats.Imported.Disqualifications++
			fmt.Printf("[ o ] > relay disqualification id: %s, type: %s, reason: %s\n", disqualification.Identifier, disqualification.Type, disqualification.Reason)
		} else {
			_, _, err = sc.ImportResult(*newStart, startModel.Result{
				Time:       dsvRelay.Endzeit.Duration(),
				ResultType: "result_list",
			})
			if err != nil {
				return &stats, err
			}
			stats.Created.Results++
			stats.Imported.Results++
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
			return &stats, err
		}
		stats.Created.Results++
		stats.Imported.Results++
	}

	return &stats, nil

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
