package importer

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/konrad2002/lenexparser/model/elements"
	"github.com/konrad2002/lenexparser/model/enums"
	importModel "github.com/swimresults/import-service/model"
	athleteModel "github.com/swimresults/swimresults-api/go/athleteapi"
	meetingModel "github.com/swimresults/swimresults-api/go/meetingapi"
	startModel "github.com/swimresults/swimresults-api/go/startapi"
)

type ProgressCallback func(progress float64, message string)

func ImportLenexFile(file string, meeting string, exclude []int, include []int, features []string, stg importModel.ImportSetting, progressCallback ProgressCallback) (*importModel.ImportFileStats, error) {
	return liveServices().importLenexFile(file, meeting, exclude, include, features, stg, progressCallback)
}

func (s services) importLenexFile(file string, meeting string, exclude []int, include []int, features []string, stg importModel.ImportSetting, progressCallback ProgressCallback) (*importModel.ImportFileStats, error) {
	ec, hc, sc, dc, rc, ac, tc := s.ec, s.hc, s.sc, s.dc, s.rc, s.ac, s.tc
	var stats importModel.ImportFileStats

	// Helper function to handle nil callback
	progress := func(pct float64, msg string) {
		if progressCallback != nil {
			progressCallback(pct, msg)
		}
	}

	// Read content via getFileReader for both local and remote sources
	buf, err1 := getFileReader(file)
	if err1 != nil {
		return nil, err1
	}

	data, err := io.ReadAll(buf)
	if err != nil {
		return nil, err
	}

	// Read LEF content directly or extract from LXF (zip) first
	var xmlString []byte
	ext := strings.ToLower(filepath.Ext(file))
	if ext == ".lxf" {
		fmt.Printf("[ unzip ] detected .lxf archive: %s\n", file)
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}

		found := false
		for _, zf := range zr.File {
			if strings.HasSuffix(strings.ToLower(zf.Name), ".lef") {
				rc, err := zf.Open()
				if err != nil {
					return nil, err
				}
				b, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					return nil, err
				}
				xmlString = b
				fmt.Printf("[ unzip ] using LEF from archive entry: %s\n", zf.Name)
				found = true
				break
			}
		}
		if !found {
			fmt.Printf("[ unzip ] no .lef file found inside archive: %s\n", file)
			return nil, fmt.Errorf("no .lef file found inside archive: %s", file)
		}
	} else {
		fmt.Printf("[ direct ] reading LEF file directly: %s\n", file)
		xmlString = data
	}

	var lenex elements.Lenex
	err = xml.Unmarshal(xmlString, &lenex)
	if err != nil {
		return nil, err
	}

	if len(lenex.Meets) == 0 {
		return nil, errors.New("no meeting in the Lenex file")
	}
	meet := lenex.Meets[0]
	running := runningLenexEvents(meet)

	eventOrdering := 1
	meetingYear := meet.AgeDate.Value.Year()

	heats := map[int]startModel.Heat{}   // map heat id to heat
	events := map[int]int{}              // map event id to event number // could be replaced by event model if necessary
	ranks := map[int][]startModel.Rank{} // map result id to ranks (no longer first occurrence, collects all with ranking Id from server)

	loc, err := time.LoadLocation(stg.TimeZone)
	if err != nil {
		return nil, errors.New("timezone " + stg.TimeZone + " is not a valid timezone")
	}

	var processedItems64 int64

	// resolveEvent maps a Lenex eventid/heatid pair to event and heat number; ok is false for heat "0",
	// which EasyWK uses for withdrawn starts (and CPS for starts without heat)
	resolveEvent := func(eventId int, heatId int) (eventNumber int, heatNumber int, ok bool) {
		if heatId == 0 {
			return events[eventId], 0, true
		}
		heat := heats[heatId]
		if heat.Number == 0 {
			return 0, 0, false
		}
		return heat.Event, heat.Number, true
	}

	// importEntry imports one ENTRY of an athlete or relay as start with its registration time;
	// base carries the athlete/relay and team fields of the start
	importEntry := func(base startModel.Start, entry elements.Entry) error {
		eventNumber, heatNumber, ok := resolveEvent(entry.EventId, entry.HeatId)
		if !ok {
			return nil
		}

		if !IsEventImportable(eventNumber, exclude, include) {
			fmt.Printf("entry of '%s' for event: '%d' => no import\n", base.AthleteName, eventNumber)
			return nil
		}

		start := base
		start.Event = eventNumber
		start.HeatNumber = heatNumber
		start.Lane = entry.Lane

		newStart, c, err := sc.ImportStart(start)
		if err != nil {
			return fmt.Errorf("event %d, start: %w", eventNumber, err)
		}
		if c {
			stats.Count(func() { stats.Created.Starts++ })
			fmt.Printf("[ ! ] start has been created from entry: id: '%s'; event: '%d', name: '%s'\n", newStart.Identifier, newStart.Event, newStart.AthleteName)
		}
		stats.Count(func() { stats.Imported.Starts++ })

		// progress unit: entry processed
		atomic.AddInt64(&processedItems64, 1)

		if entry.EntryTime.Milliseconds() > 0 {
			resultModel := startModel.Result{
				Time:       entry.EntryTime.Duration,
				ResultType: "registration",
			}

			_, _, err = sc.ImportResult(*newStart, resultModel)
			if err != nil {
				return fmt.Errorf("event %d, entry time: %w", eventNumber, err)
			}
			stats.Count(func() { stats.Created.Results++ })
			stats.Count(func() { stats.Imported.Results++ })
		}
		return nil
	}

	// importResult imports one RESULT of an athlete or relay: start with ranks and points, registration,
	// split, final times (feature "result") and disqualifications (feature "disqualification")
	importResult := func(base startModel.Start, result elements.Result) error {
		eventNumber, heatNumber, ok := resolveEvent(result.EventId, result.HeatId)
		if !ok {
			return nil
		}

		if !IsEventImportable(eventNumber, exclude, include) {
			fmt.Printf("result of '%s' for event: '%d' => no import\n", base.AthleteName, eventNumber)
			return nil
		}

		resultRanks := ranks[result.ResultId]

		start := base
		start.Event = eventNumber
		start.HeatNumber = heatNumber
		start.Lane = result.Lane
		start.Rank = bestPlace(resultRanks) // best place; start-service also derives it from ranks
		start.Certified = true
		start.Ranks = resultRanks // all ranks with their ranking id, so no separate rank import necessary
		start.Points = result.Points

		fmt.Printf("[   ] import start from result: event: '%d', name: '%s', rank: %d\n", start.Event, start.AthleteName, start.Rank)

		newStart, c, err := sc.ImportStart(start)
		if err != nil {
			return fmt.Errorf("event %d, start: %w", eventNumber, err)
		}
		if c {
			stats.Count(func() { stats.Created.Starts++ })
			fmt.Printf("[ ! ] start has been created from result: id: '%s'; event: '%d', name: '%s'\n", newStart.Identifier, newStart.Event, newStart.AthleteName)
		}
		stats.Count(func() { stats.Imported.Starts++ })

		if slices.Contains(features, "result") {
			var times []startModel.Result
			if result.EntryTime.Milliseconds() > 0 {
				times = append(times, startModel.Result{Time: result.EntryTime.Duration, ResultType: "registration"})
			}
			for _, split := range result.Splits {
				times = append(times, startModel.Result{Time: split.SwimTime.Duration, ResultType: "lap", LapMeters: split.Distance})
			}
			if result.SwimTime.Milliseconds() > 0 {
				times = append(times, startModel.Result{Time: result.SwimTime.Duration, ResultType: "result_list"})
			}
			for _, t := range times {
				_, _, err = sc.ImportResult(*newStart, t)
				if err != nil {
					return fmt.Errorf("event %d, time: %w", eventNumber, err)
				}
				stats.Count(func() { stats.Created.Results++ })
				stats.Count(func() { stats.Imported.Results++ })
			}
		}

		disqType := ""
		switch result.Status {
		case enums.ResultStatusDSQ:
			disqType = "disqualified"
		case enums.ResultStatusDNS:
			disqType = "dns"
		case enums.ResultStatusDNF:
			disqType = "dnf"
		case enums.ResultStatusSICK:
			disqType = "sick"
		case enums.ResultStatusWDR:
			disqType = "withdrawn"
		}

		if disqType != "" && slices.Contains(features, "disqualification") {
			disqualification, created, err := dc.ImportDisqualification(*newStart, result.Comment, disqType, time.UnixMicro(0))
			if err != nil {
				return fmt.Errorf("event %d, disqualification: %w", eventNumber, err)
			}
			cs := 'o'
			if created {
				cs = '+'
				stats.Count(func() { stats.Created.Disqualifications++ })
			}
			stats.Count(func() { stats.Imported.Disqualifications++ })
			fmt.Printf("[ %c ] > id: %s, type: %s, reason: %s\n", cs, disqualification.Identifier, disqualification.Type, disqualification.Reason)
		}

		// progress unit: result processed (count once per result)
		atomic.AddInt64(&processedItems64, 1)
		return nil
	}

	// helper to process one athlete including starts, results, splits and disqualifications
	processAthleteForTeam := func(teamName string, teamImported athleteModel.Team, athlete elements.Athlete) error {
		dsvAthlete, err := strconv.Atoi(athlete.License)
		if err != nil {
			dsvAthlete = 0
		}

		importAthlete := athleteModel.Athlete{
			Name:      athlete.Firstname + " " + athlete.Lastname,
			Firstname: athlete.Firstname,
			Lastname:  athlete.Lastname,
			Year:      athlete.Birthdate.Year(),
			DsvId:     dsvAthlete,
			Team: athleteModel.Team{
				Identifier: teamImported.Identifier,
			},
		}

		switch athlete.Gender {
		case enums.GenderFemale:
			importAthlete.Gender = "FEMALE"
		case enums.GenderMale:
			importAthlete.Gender = "MALE"
		default:
			importAthlete.Gender = "MIXED"
		}

		newAthlete, created, err := ac.ImportAthlete(importAthlete, meeting)
		if err != nil {
			return err
		}
		cs := 'o'
		if created {
			cs = '+'
			stats.Count(func() { stats.Created.Athletes++ })
		}
		stats.Count(func() { stats.Imported.Athletes++ })
		fmt.Printf("[ %c ] > id: %s, name: %s, part: %s\n", cs, newAthlete.Identifier, newAthlete.Name, newAthlete.Participation)

		base := startModel.Start{
			Meeting:         meeting,
			Athlete:         newAthlete.Identifier,
			AthleteName:     athlete.Firstname + " " + athlete.Lastname,
			AthleteYear:     athlete.Birthdate.Year(),
			AthleteTeam:     newAthlete.Team.Identifier,
			AthleteTeamName: teamName,
		}

		for _, entry := range athlete.Entries {
			if err := importEntry(base, entry); err != nil {
				importFailed(&stats, fmt.Sprintf("entry of '%s' (%s)", base.AthleteName, teamName), err)
			}
		}

		for _, result := range athlete.Results {
			if err := importResult(base, result); err != nil {
				importFailed(&stats, fmt.Sprintf("result of '%s' (%s)", base.AthleteName, teamName), err)
			}
		}

		return nil
	}

	// relays are imported like athletes, but without athlete, identified by name within their team
	processRelayForTeam := func(teamImported athleteModel.Team, relay elements.Relay, name string) {
		base := startModel.Start{
			Meeting:         meeting,
			AthleteName:     name,
			AthleteTeam:     teamImported.Identifier,
			AthleteTeamName: teamImported.Name,
			IsRelay:         true,
		}

		for _, entry := range relay.Entries {
			if err := importEntry(base, entry); err != nil {
				importFailed(&stats, fmt.Sprintf("entry of relay '%s' (%s)", base.AthleteName, teamImported.Name), err)
			}
		}

		for _, result := range relay.Results {
			if err := importResult(base, result); err != nil {
				importFailed(&stats, fmt.Sprintf("result of relay '%s' (%s)", base.AthleteName, teamImported.Name), err)
			}
		}
	}

	// CALCULATE TOTAL ITEMS FOR PROGRESS TRACKING
	totalTeams := len(meet.Clubs)
	totalAthletes := 0
	totalEntries := 0
	totalResults := 0
	totalHeats := 0
	totalEvents := 0
	totalAgeGroups := 0

	for _, session := range meet.Sessions {
		for _, event := range session.Events {
			totalEvents++
			totalAgeGroups += len(event.AgeGroups)
			totalHeats += len(event.Heats)
		}
	}

	for _, team := range meet.Clubs {
		totalAthletes += len(team.Athletes)
		for _, athlete := range team.Athletes {
			totalEntries += len(athlete.Entries)
			totalResults += len(athlete.Results)
		}
		for _, relay := range team.Relays {
			totalEntries += len(relay.Entries)
			totalResults += len(relay.Results)
		}
	}

	totalItems := totalEvents + totalAgeGroups + totalHeats + totalTeams + totalAthletes + totalEntries + totalResults
	processedItems := 0
	// atomic counter tracks athlete-related work units only (entries + results)
	processedItems64 = 0
	athleteWorkTotal := totalEntries + totalResults

	progress(20, fmt.Sprintf("Starting import with %d total items to process", totalItems))

	for _, session := range meet.Sessions {
		for _, event := range session.Events {
			processedItems++

			// EVENT IMPORT
			fmt.Printf("%d", event.Number)

			println("event import")

			importEvent := meetingModel.Event{
				Number:   event.Number,
				Distance: event.SwimStyle.Distance,
				Meeting:  meeting,
				Ordering: eventOrdering,
			}

			events[event.EventId] = event.Number

			eventOrdering++

			switch event.Gender {
			case enums.EventGenderFemale:
				importEvent.Gender = "FEMALE"
				break
			case enums.EventGenderMale:
				importEvent.Gender = "MALE"
				break
			default:
				importEvent.Gender = "MIXED"
			}

			if event.SwimStyle.RelayCount > 1 {
				importEvent.RelayDistance = fmt.Sprintf("%dx%d", event.SwimStyle.RelayCount, event.SwimStyle.Distance)
				importEvent.Distance = event.SwimStyle.RelayCount * event.SwimStyle.Distance
			}

			if IsEventImportable(event.Number, exclude, include) { // only import if in import list, but do not skip, heats need to be set
				if slices.Contains(features, "event") {
					newEvent, created, err3 := ec.ImportEvent(importEvent, string(event.SwimStyle.Stroke), session.Number)
					if err3 != nil {
						importFailed(&stats, fmt.Sprintf("event %d with all its starts", event.Number), err3)
						if err := stats.Unreachable(); err != nil {
							return &stats, err
						}
						// starts must not point to a missing event; the heats are still collected below
						exclude = append(slices.Clone(exclude), event.Number)
						event.AgeGroups = nil
					}

					if err3 == nil {
						if created {
							stats.Count(func() { stats.Created.Events++ })
							print("(+) ")
						} else {
							print("( ) ")
						}
						println(newEvent.Number)

						stats.Count(func() { stats.Imported.Events++ })
					}
				}

				// AGE GROUP IMPORT
				for ageGroupIndex, ageGroup := range event.AgeGroups {
					processedItems++

					// <AGEGROUP agemax="15" agemin="10" agegroupid="1" /> -> 2011 - 2016
					// <AGEGROUP agemax="-1" agemin="10" agegroupid="2" /> -> 2011 and older

					minAge := meetingYear - ageGroup.AgeMin // in 2026: 2026 - 10 = 2016; 2026 - 10 = 2016
					maxAge := meetingYear - ageGroup.AgeMax // in 2026: 2026 - 15 = 2011; 2026 - (-1) = 2027 (but has to be set to high value to work as max age)

					if ageGroup.AgeMax <= 0 {
						maxAge = 0 // and older
					}

					if ageGroup.AgeMin <= 0 {
						minAge = 0 // and younger
					}

					importRanking := startModel.Ranking{
						Meeting:  meeting,
						Event:    event.Number,
						MinAge:   strconv.Itoa(minAge),
						MaxAge:   strconv.Itoa(maxAge),
						IsYear:   true,
						Name:     ageGroup.Name,
						LenexId:  strconv.Itoa(ageGroup.AgeGroupId),
						Ordering: ageGroupIndex + 1,
					}

					switch ageGroup.Gender {
					case enums.AgeGroupGenderFemale:
						importRanking.Gender = "FEMALE"
						break
					case enums.AgeGroupGenderMale:
						importRanking.Gender = "MALE"
						break
					case enums.AgeGroupGenderMixed:
						importRanking.Gender = "MIXED"
					default:
						importRanking.Gender = "UNSET"
					}

					// import feature check for age group has to be skipped as ranking ids needed for start import, so import is done regardless of feature flag

					newRanking, created, err5 := rc.ImportRanking(importRanking)
					if err5 != nil {
						importFailed(&stats, fmt.Sprintf("event %d, age group '%s'", event.Number, ageGroup.Name), err5)
						if err := stats.Unreachable(); err != nil {
							return &stats, err
						}
						continue
					}

					if created {
						stats.Count(func() { stats.Created.AgeGroups++ })
						print("(+) ")
					} else {
						print("( ) ")
					}
					println(newRanking.Name)

					stats.Count(func() { stats.Imported.AgeGroups++ })

					// COLLECT RANKS
					// places of an event that is still running are too good, as the faster ones may still come
					if !running[event.EventId] {
						addLenexRanks(ranks, ageGroup, newRanking.Identifier)
					}

				}

			} else {
				print(" => no import")
			}

			// HEATS
			for _, heat := range event.Heats {
				processedItems++

				startTime := heat.Daytime.Time

				// if Daytime does not include but date only hours, add date of the session
				if startTime.Year() < 1980 {
					startTime = time.Date(session.Date.Year(), session.Date.Month(), session.Date.Day(), startTime.Hour(), startTime.Minute(), startTime.Second(), startTime.Nanosecond(), loc)
				}

				heatModel := startModel.Heat{
					Meeting:         meeting,
					Event:           event.Number,
					Number:          heat.Number,
					StartEstimation: startTime,
				}

				stats.Count(func() { stats.Found.Heats++ })

				// TODO: for EasyWk heat 0 contains withdrawn starts, for CPS starts with heat="0" (not correct lenex) are start lists/no heat starts
				if heat.Number == 0 {
					heats[heat.HeatId] = heatModel // set to heat model so later can check if number == 0
					continue
				}

				if IsEventImportable(event.Number, exclude, include) { // only import if in import list, but do not skip, heats need to be set
					// IMPORT HEAT

					if slices.Contains(features, "heat") {
						newHeat, c, err := hc.ImportHeat(heatModel)
						if err != nil {
							importFailed(&stats, fmt.Sprintf("event %d, heat %d", event.Number, heat.Number), err)
							if err := stats.Unreachable(); err != nil {
								return &stats, err
							}
							continue
						}
						fmt.Printf("[ o ] import heat: event: '%d', number: '%d', start: '%s', start before: '%s'\n", newHeat.Event, newHeat.Number, newHeat.StartEstimation, startTime)

						if c {
							stats.Count(func() { stats.Created.Heats++ })
						}
						stats.Count(func() { stats.Imported.Heats++ })

						heatModel = *newHeat
					}
				}

				heats[heat.HeatId] = heatModel
			}
		}
	}

	// TEAMS
	for _, team := range meet.Clubs {
		processedItems++

		stateId, err := strconv.Atoi(team.Region)
		if err != nil {
			stateId = 0
		}

		dsv, err := strconv.Atoi(team.Code)
		if err != nil {
			dsv = 0
		}

		importTeam := athleteModel.Team{ // TODO: check if Contact, Address and Website overwrites
			Name:    team.Name,
			Country: string(team.Nation),
			DsvId:   dsv,
			StateId: stateId,
			Contact: athleteModel.Contact{
				Name:  team.Contact.Name,
				EMail: team.Contact.Email,
				Phone: team.Contact.Phone,
				Fax:   team.Contact.Fax,
			},
			Address: athleteModel.Address{
				Street:     team.Contact.Street,
				Number:     team.Contact.Street2,
				City:       team.Contact.City,
				PostalCode: team.Contact.Zip,
			},
			Website: team.Contact.Internet,
		}

		newTeam, created, err := tc.ImportTeam(importTeam, meeting)
		if err != nil {
			importFailed(&stats, fmt.Sprintf("team '%s' with all its athletes", team.Name), err)
			if err := stats.Unreachable(); err != nil {
				return &stats, err
			}
			continue
		}
		cs := 'o'
		if created {
			cs = '+'
			stats.Count(func() { stats.Created.Teams++ })
		}
		stats.Count(func() { stats.Imported.Teams++ })
		fmt.Printf("[ %c ] > id: %s, name: %s, part: %s\n", cs, newTeam.Identifier, newTeam.Name, newTeam.Participation)

		// ATHLETES (bounded concurrency: N=5)
		const athleteWorkers = 5
		sem := make(chan struct{}, athleteWorkers)
		var wg sync.WaitGroup
		for _, athlete := range team.Athletes {
			sem <- struct{}{}
			wg.Add(1)
			go func(a elements.Athlete) {
				defer wg.Done()
				defer func() { <-sem }()
				defer func() {
					// a panic in a goroutine isn't caught by the caller and would end the whole service
					if p := recover(); p != nil {
						fmt.Printf("panic while importing athlete: %v\n%s\n", p, debug.Stack())
						importFailed(&stats, fmt.Sprintf("athlete '%s %s' (%s)", a.Firstname, a.Lastname, team.Name), fmt.Errorf("%v", p))
					}
				}()
				if err := processAthleteForTeam(team.Name, *newTeam, a); err != nil {
					importFailed(&stats, fmt.Sprintf("athlete '%s %s' (%s)", a.Firstname, a.Lastname, team.Name), err)
					return
				}
				// progress after athlete finished
				units := atomic.LoadInt64(&processedItems64)
				var progressPct float64
				if athleteWorkTotal > 0 {
					progressPct = 20 + (float64(units)/float64(athleteWorkTotal))*75
				} else {
					progressPct = 20
				}
				if progressPct > 95 {
					progressPct = 95
				}
				progress(progressPct, fmt.Sprintf("Processing athletes: %d / %d", units, athleteWorkTotal))
			}(athlete)
		}
		// wait for team athletes to finish before moving to next team
		wg.Wait()
		if err := stats.Unreachable(); err != nil {
			return &stats, err
		}

		relayNames := lenexRelayNames(team.Relays)
		for i, relay := range team.Relays {
			processRelayForTeam(*newTeam, relay, relayNames[i])
		}
	}

	fmt.Printf(" +==============================+ \n")

	progress(95, "Finalizing import...")

	return &stats, nil
}

// lenexRelayNames names the relays of a club: their own name or, as EasyWK exports them without one, the
// relay number (see relayName). Relay numbers are unique per club and gender, but EasyWK sometimes exports
// several relays of a club with the same number (IESC26: two "1"s per event); those get the next free number,
// as start-service identifies relays by name and team.
func lenexRelayNames(relays []elements.Relay) []string {
	used := map[enums.EventGender]map[int]bool{}
	for _, relay := range relays {
		if used[relay.Gender] == nil {
			used[relay.Gender] = map[int]bool{}
		}
		used[relay.Gender][relay.Number] = true
	}

	names := make([]string, len(relays))
	seen := map[enums.EventGender]map[int]bool{}
	for i, relay := range relays {
		if name := strings.TrimSpace(relay.Name); name != "" {
			names[i] = name
			continue
		}
		if seen[relay.Gender] == nil {
			seen[relay.Gender] = map[int]bool{}
		}
		number := relay.Number
		if seen[relay.Gender][number] {
			for number = 1; used[relay.Gender][number]; number++ {
			}
			used[relay.Gender][number] = true
		}
		seen[relay.Gender][number] = true
		names[i] = relayName(number)
	}
	return names
}

// runningLenexEvents returns the ids of the events that aren't finished in this file: one of their heats has entries but no
// result yet, and nothing that follows it has a time. The second condition keeps the places of an event in which a whole
// heat didn't start and was exported without results.
func runningLenexEvents(meet elements.Meet) map[int]bool {
	entries, results, swum := map[int]int{}, map[int]int{}, map[int]bool{} // by heat id
	count := func(e []elements.Entry, r []elements.Result) {
		for _, entry := range e {
			entries[entry.HeatId]++
		}
		for _, result := range r {
			hasTime := result.SwimTime.Milliseconds() > 0
			if hasTime || result.Status != "" {
				results[result.HeatId]++
			}
			if hasTime { // a withdrawal can be noted long before the heat
				swum[result.HeatId] = true
			}
		}
	}
	for _, club := range meet.Clubs {
		for _, athlete := range club.Athletes {
			count(athlete.Entries, athlete.Results)
		}
		for _, relay := range club.Relays {
			count(relay.Entries, relay.Results)
		}
	}

	// from the end of the program to the last heat with a time
	running := map[int]bool{}
	for _, session := range slices.Backward(meet.Sessions) {
		for _, event := range slices.Backward(session.Events) {
			for _, heat := range slices.Backward(event.Heats) {
				if swum[heat.HeatId] {
					return running
				}
				if heat.Number == 0 || results[heat.HeatId] > 0 {
					continue
				}
				// result files without any entries (older EasyWK versions) only list the heats
				if entries[heat.HeatId] > 0 || len(entries) == 0 {
					running[event.EventId] = true
				}
			}
		}
	}
	return running
}

// addLenexRanks collects the places of one AGEGROUP by result id. Place -1 (DSQ, DNS, withdrawn) keeps the result in
// the ranking without a place (rank 0).
func addLenexRanks(ranks map[int][]startModel.Rank, ageGroup elements.AgeGroup, rankingId startModel.ObjectId) {
	for _, ranking := range ageGroup.Rankings {
		ranks[ranking.ResultId] = append(ranks[ranking.ResultId], startModel.Rank{
			Rank:      max(ranking.Place, 0),
			RankingId: rankingId,
		})
	}
}

// bestPlace is the lowest place above 0 of the ranks, 0 if none has a place
func bestPlace(ranks []startModel.Rank) int {
	best := 0
	for _, r := range ranks {
		if r.Rank > 0 && (best == 0 || r.Rank < best) {
			best = r.Rank
		}
	}
	return best
}
