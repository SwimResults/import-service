package importer

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/ledongthuc/pdf"
	importModel "github.com/swimresults/import-service/model"
	"github.com/swimresults/service-core/misc"
	athleteModel "github.com/swimresults/swimresults-api/go/athleteapi"
	model "github.com/swimresults/swimresults-api/go/meetingapi"
	startModel "github.com/swimresults/swimresults-api/go/startapi"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ReadPdf opens pdf under given path and reads plain text to a buffer and returns content as string
func ReadPdf(path string) (string, error) {
	f, r, err := pdf.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var buf bytes.Buffer
	b, err := r.GetPlainText()
	if err != nil {
		return "", err
	}

	buf.ReadFrom(b)
	return buf.String(), nil
}

// GetPdfFileContent fetches pdf from source (local path or online source) and returns content as text string
func GetPdfFileContent(file string) (string, error) {
	reader, err := GetPdfReader(file)
	if err != nil {
		return "", err
	}

	var bf bytes.Buffer
	b, err := reader.GetPlainText()
	if err != nil {
		return "", err
	}

	_, err = bf.ReadFrom(b)
	if err != nil {
		return "", err
	}

	return bf.String(), nil
}

// GetPdfReader fetches pdf from source (local path or online source) and returns pdf.Reader
func GetPdfReader(file string) (*pdf.Reader, error) {
	buf, err := getFileReader(file)
	if err != nil {
		return nil, err
	}

	buff := bytes.NewBuffer([]byte{})
	_, err = io.Copy(buff, buf)
	if err != nil {
		return nil, err
	}

	rdr := bytes.NewReader(buff.Bytes())

	return pdf.NewReader(rdr, rdr.Size())
}

// ImportPdfStartListFile takes the path to a pdf file that contains a start
// list and runs the import ImportPdfStartList
func ImportPdfStartListFile(file string, meeting string, exclude []int, include []int, stg importModel.ImportPdfStartListSettings) (*importModel.ImportFileStats, error) {
	return liveServices().importPdfStartListFile(file, meeting, exclude, include, stg)
}

func (s services) importPdfStartListFile(file string, meeting string, exclude []int, include []int, stg importModel.ImportPdfStartListSettings) (*importModel.ImportFileStats, error) {
	text, err := GetPdfFileContent(file)
	if err != nil {
		return nil, err
	}

	return s.importPdfStartList(text, meeting, exclude, include, stg)
}

// ImportPdfStartList takes the path to a pdf file that contains a start
// list. All events, teams, athletes, heats and starts will be imported.
// If exclude is set, given event numbers will be excluded from import.
// If include is set, only given event numbers will be imported.
//
// For import process details see documentation on GitHub.
func ImportPdfStartList(text string, meeting string, exclude []int, include []int, stg importModel.ImportPdfStartListSettings) (*importModel.ImportFileStats, error) {
	return liveServices().importPdfStartList(text, meeting, exclude, include, stg)
}

func (s services) importPdfStartList(text string, meeting string, exclude []int, include []int, stg importModel.ImportPdfStartListSettings) (*importModel.ImportFileStats, error) {
	ec, hc, sc, ac, tc := s.ec, s.hc, s.sc, s.ac, s.tc

	var stats importModel.ImportFileStats
	var err error

	for _, omit := range stg.OmitFirst {
		text = strings.ReplaceAll(text, omit, "")
	}

	// split by event
	eventSplit := strings.Split(text, stg.EventSeparator)
	for _, eventString := range eventSplit {

		// eliminate some events
		if shouldSkip(eventString, stg.EventSkipStrings, stg.EventRequiredStrings) {
			continue
		}

		event := model.Event{
			Meeting: meeting,
		}

		eventNumberSplit := strings.SplitN(eventString, stg.EventNumberSeparator, 2)
		event.Number, err = strconv.Atoi(trim(eventNumberSplit[0]))
		if err != nil {
			return &stats, err
		}

		if event.Number <= 0 {
			continue
		}

		if !IsEventImportable(event.Number, exclude, include) {
			continue
		}

		distanceSplit := strings.SplitN(eventNumberSplit[1], stg.DistanceSeparator, 2)
		distance := trim(distanceSplit[0])
		event.Distance, event.RelayDistance, err = parsePdfDistance(distance)
		if err != nil {
			return &stats, err
		}

		var style string
		pos := 1000
		for _, gender := range stg.GenderMapping {
			genderPos := strings.Index(distanceSplit[1], gender[0])
			if genderPos > 0 && genderPos < pos {
				pos = genderPos
				event.Gender = gender[1]
				style = trim(substr(distanceSplit[1], gender[0]))
			}
		}

		if shouldSkip(style, stg.StyleNameSkipStrings, []string{}) {
			importError(fmt.Sprintf("skipped event %d with style '%s'", event.Number, style), errors.New(""))
			continue
		}

		fmt.Printf("WK %d - %dm %s (%s)\n", event.Number, event.Distance, style, event.Gender)

		// +===========================+
		//        EVENT IMPORT
		// +===========================+

		stats.Found.Events++

		if runImport() {
			_, c, err := ec.ImportEvent(event, style, 1)
			if err != nil {
				importFailed(&stats, fmt.Sprintf("import event request failed for event %d!", event.Number), err)
				continue
			}
			if c {
				stats.Created.Events++
			}
			stats.Imported.Events++
		}

		// +===========================+
		//        HEAT PARSING
		// +===========================+

		heatSplit := strings.Split(eventString, stg.HeatSeparator)

		for _, heatString := range heatSplit {

			// eliminate some heats
			if shouldSkip(heatString, stg.HeatSkipStrings, stg.HeatRequiredStrings) {
				continue
			}

			heat := startModel.Heat{
				Meeting: meeting,
				Event:   event.Number,
			}

			heatNumberString := trim(substr(heatString, stg.HeatNumberSeparator))
			heat.Number, err = strconv.Atoi(heatNumberString)
			if err != nil {
				unreadable(&stats, fmt.Sprintf("failed to parse number for heat %d/%s!", event.Number, heatNumberString), err)
				continue
			}

			var heatTimeString string
			if stg.HeatHasNoTime == false {
				heatTimeString = trim(substrr(substr(heatString, stg.HeatTimeRightSeparator), stg.HeatTimeLeftSeparator))
				heat.StartEstimation, err = time.Parse(stg.HeatTimeLayout, heatTimeString)
				if err != nil {
					unreadable(&stats, fmt.Sprintf("failed to parse time for heat %d/%d!", event.Number, heat.Number), err)
					continue
				}
			} else {
				heatTimeString = heatString
			}

			fmt.Printf("\tHeat %d (%s)\n", heat.Number, heat.StartEstimation.Format("15:04"))

			// +===========================+
			//          HEAT IMPORT
			// +===========================+

			stats.Found.Heats++
			if runImport() {
				_, c, err := hc.ImportHeat(heat)
				if err != nil {
					importFailed(&stats, fmt.Sprintf("import heat request failed for heat %d/%d!", event.Number, heat.Number), err)
					continue
				}
				if c {
					stats.Created.Heats++
				}
				stats.Imported.Heats++
			}

			// +=================================+
			//    LANE / ATHLETE / TEAM PARSING
			// +=================================+
			laneSplit := strings.Split(heatString, stg.LaneSeparator)
			for _, laneString := range laneSplit {
				// eliminate some heats
				if shouldSkip(laneString, stg.LaneSkipStrings, []string{}) {
					continue
				}

				if stg.LaneRightSeparator != "" {
					laneString = trim(substr(laneString, stg.LaneRightSeparator))
				}

				laneNumberRegex := regexp.MustCompile(stg.LaneNumberPattern)
				yearRegex := regexp.MustCompile(stg.YearPattern)
				swimTimeRegex := regexp.MustCompile(stg.SwimTimePattern)

				laneNumberSplit := laneNumberRegex.Split(laneString, 2)

				if len(laneNumberSplit) != 2 || trim(laneNumberSplit[1]) == "" {
					fmt.Printf("\t\tLane %s - skipping empty lane...\n", laneNumberSplit[0])
					continue
				}

				isOpen := false
				var yearSplit []string
				if strings.Contains(laneNumberSplit[1], stg.YearOpenString) {
					yearSplit = strings.SplitN(laneNumberSplit[1], stg.YearOpenString, 2)
					isOpen = true
				} else {
					yearSplit = yearRegex.Split(laneNumberSplit[1], 2)
				}

				if len(yearSplit) < 2 {
					unreadable(&stats, fmt.Sprintf("no year found for lane %d/%d with content '%s'", event.Number, heat.Number, laneString), errors.New("unexpected lane format"))
					continue
				}

				swimTimeSplit := swimTimeRegex.Split(yearSplit[1], 2)

				athleteNameString := trim(yearSplit[0])
				teamNameString := trim(swimTimeSplit[0])
				laneNumberString := trim(substr(laneString, athleteNameString))
				yearString := trim(substrr(substr(laneString, yearSplit[1]), athleteNameString))
				swimTimeRestString := trim(substrr(yearSplit[1], teamNameString))
				if event.RelayDistance != "" {
					// "1. Mannschaft (X)" -> "1. Mannschaft", like in result lists
					athleteNameString = relayGenderSuffix.ReplaceAllString(athleteNameString, "")
				}

				laneNumber, err := strconv.Atoi(laneNumberString)
				if err != nil {
					unreadable(&stats, fmt.Sprintf("failed to parse number for lane %d/%d/%s!", event.Number, heat.Number, laneNumberString), err)
					continue
				}

				athleteYear := 0
				if !isOpen {
					athleteYear, err = strconv.Atoi(yearString)
					if err != nil {
						unreadable(&stats, fmt.Sprintf("failed to parse athlete year for lane %d/%d/%d!", event.Number, heat.Number, laneNumber), err)
						continue
					}
				}

				team := athleteModel.Team{
					Name: teamNameString,
				}

				// +===========================+
				//          TEAM IMPORT
				// +===========================+

				stats.Found.Teams++
				if runImport() {
					newTeam, c, err := tc.ImportTeam(team, meeting)
					if err != nil {
						importFailed(&stats, fmt.Sprintf("import team request failed for start %d/%d/%d and team '%s'!", event.Number, heat.Number, laneNumber, team.Name), err)
						continue
					}
					if c {
						stats.Created.Teams++
					}
					stats.Imported.Teams++

					team = *newTeam
				}

				athlete := athleteModel.Athlete{
					Name:   athleteNameString,
					Year:   athleteYear,
					Gender: event.Gender,
					Team:   team,
				}

				// +===========================+
				//        ATHLETE IMPORT
				// +===========================+
				if event.RelayDistance == "" {

					stats.Found.Athletes++
					if runImport() {
						newAthlete, c, err := ac.ImportAthlete(athlete, meeting)
						if err != nil {
							importFailed(&stats, fmt.Sprintf("import athlete request failed for start %d/%d/%d and athlete '%s'!", event.Number, heat.Number, laneNumber, athlete.Name), err)
							continue
						}
						if c {
							stats.Created.Athletes++
						}
						stats.Imported.Athletes++

						athlete = *newAthlete
					}
				}

				start := startModel.Start{
					Meeting:         meeting,
					Event:           event.Number,
					HeatNumber:      heat.Number,
					Lane:            laneNumber,
					Athlete:         athlete.Identifier,
					AthleteName:     athlete.Name,
					AthleteYear:     athleteYear,
					AthleteTeam:     team.Identifier,
					AthleteTeamName: team.Name,
				}

				if event.RelayDistance != "" {
					start.IsRelay = true
				}

				// +===========================+
				//         START IMPORT
				// +===========================+

				stats.Found.Starts++
				if runImport() {
					newStart, c, err := sc.ImportStart(start)
					if err != nil {
						importFailed(&stats, fmt.Sprintf("import start request failed for start %d/%d/%d!", event.Number, heat.Number, start.Lane), err)
						continue
					}
					if c {
						stats.Created.Starts++
					}
					stats.Imported.Starts++

					start = *newStart
				}

				if len(swimTimeRestString) < 8 {
					importError(fmt.Sprintf("no registration time for start %d/%d/%d with content '%s'", event.Number, heat.Number, start.Lane, swimTimeRestString), errors.New("unexpected lane format"))
					continue
				}
				swimTimeString := swimTimeRestString[:8]
				dur, err := SwimTimeToDuration(swimTimeString)
				if err != nil {
					unreadable(&stats, fmt.Sprintf("failed to parse duration for start %d/%d/%d with content '%s'", event.Number, heat.Number, start.Lane, swimTimeString), err)
					continue
				}

				result := startModel.Result{
					Time:       dur,
					ResultType: "registration",
				}

				// +===========================+
				//        RESULT IMPORT
				// +===========================+

				stats.Found.Results++
				if runImport() {
					_, c, err := sc.ImportResult(start, result)
					if err != nil {
						importFailed(&stats, fmt.Sprintf("import result request failed for start %d/%d/%d!", event.Number, heat.Number, start.Lane), err)
						continue
					}
					if c {
						stats.Created.Results++
					}
					stats.Imported.Results++
				}

				fmt.Printf("\t\tLane %d - %s (%d) %s -> %s\n", start.Lane, start.AthleteName, start.AthleteYear, start.AthleteTeamName, dur.String())
			}
		}
	}
	return &stats, nil
}

type importedKey struct {
	event   int
	athlete string
}

// ImportPdfResultListFile takes the path to a pdf file that contains a result
// list and runs the import ImportPdfResultList
func ImportPdfResultListFile(file string, meeting string, exclude []int, include []int, stg importModel.ImportPdfResultListSettings) (*importModel.ImportFileStats, error) {
	return liveServices().importPdfResultListFile(file, meeting, exclude, include, stg)
}

func (s services) importPdfResultListFile(file string, meeting string, exclude []int, include []int, stg importModel.ImportPdfResultListSettings) (*importModel.ImportFileStats, error) {
	text, err := GetPdfFileContent(file)
	if err != nil {
		return nil, err
	}

	return s.importPdfResultList(text, meeting, exclude, include, stg)
}

// ImportPdfResultList takes the path to a pdf file that contains a result
// list. All teams, athletes and results will be imported.
// If exclude is set, given event numbers will be excluded from import.
// If include is set, only given event numbers will be imported.
//
// For import process details see documentation on GitHub.
func ImportPdfResultList(text string, meeting string, exclude []int, include []int, stg importModel.ImportPdfResultListSettings) (*importModel.ImportFileStats, error) {
	return liveServices().importPdfResultList(text, meeting, exclude, include, stg)
}

func (s services) importPdfResultList(text string, meeting string, exclude []int, include []int, stg importModel.ImportPdfResultListSettings) (*importModel.ImportFileStats, error) {
	ec, sc, dc, tc := s.ec, s.sc, s.dc, s.tc

	var stats importModel.ImportFileStats
	var err error

	teams, _, err := tc.GetTeamsByMeeting(meeting)
	if err != nil {
		return nil, err
	}

	importedAthletes := make(map[importedKey]bool)

	lastEvent := 0
	results := make(map[int][]string)
	disqualifications := make(map[int][]string)
	var rankCount int
	var rankRepetition int

	// split by event
	eventSplit := strings.Split(text, stg.EventSeparator)
	for _, eventString := range eventSplit {

		// eliminate some events
		if shouldSkip(eventString, stg.EventSkipStrings, stg.EventRequiredStrings) {
			continue
		}

		event := model.Event{
			Meeting: meeting,
		}

		eventNumberSplit := strings.SplitN(eventString, stg.EventNumberSeparator, 2)

		eventNumberString := trim(eventNumberSplit[0])

		event.Number, err = strconv.Atoi(eventNumberString)
		if err != nil {
			importWarning(fmt.Sprintf("event number is not a number, try to separate multiple event numbers using '%s' at '%s'", stg.EventMultipleNumbersSeparator, eventNumberString))
			importError("ATTENTION! This feature is not implemented yet!", nil)
			continue
		}

		if event.Number <= 0 {
			continue
		}

		if !IsEventImportable(event.Number, exclude, include) {
			continue
		}

		distanceSplit := strings.SplitN(eventNumberSplit[1], stg.DistanceSeparator, 2)
		distance := trim(distanceSplit[0])
		event.Distance, event.RelayDistance, err = parsePdfDistance(distance)
		if err != nil {
			return &stats, err
		}

		var style string
		pos := 1000
		for _, gender := range stg.GenderMapping {
			genderPos := strings.Index(distanceSplit[1], gender[0])
			if genderPos > 0 && genderPos < pos {
				pos = genderPos
				event.Gender = gender[1]
				style = trim(substr(distanceSplit[1], gender[0]))
			}
		}

		if shouldSkip(style, stg.StyleNameSkipStrings, []string{}) {
			importError(fmt.Sprintf("skipped event %d with style '%s'", event.Number, style), errors.New(""))
			continue
		}

		fmt.Printf("WK %d - %dm %s (%s)\n", event.Number, event.Distance, style, event.Gender)

		// +===========================+
		//        EVENT IMPORT
		// +===========================+

		stats.Found.Events++
		if runImport() {
			_, c, err := ec.ImportEvent(event, style, 1)
			if err != nil {
				importFailed(&stats, fmt.Sprintf("import event request failed for event %d!", event.Number), err)
				continue
			}
			if c {
				stats.Created.Events++
			}
			stats.Imported.Events++
		}

		// +===========================+
		//           RATING
		// +===========================+

		var ratingSplit []string
		ratingSplit = append(ratingSplit, eventString)
		for _, separator := range stg.RatingSeparators {
			var newSplits []string
			for _, split := range ratingSplit {
				newSplit := strings.Split(split, separator)
				newSplits = append(newSplits, newSplit...)
			}
			ratingSplit = newSplits
		}

		if lastEvent != event.Number {
			lastEvent = event.Number
			rankCount = 1
			rankRepetition = 0
		}

		for _, ratingString := range ratingSplit {

			for _, separator := range stg.RatingRightSeparators {
				if strings.Contains(ratingString, separator) {
					ratingString = substr(ratingString, separator)
				}
			}

			// extract result rows
			if strings.Contains(ratingString, stg.ResultSeparator) {
				resultsString := substrr(ratingString, stg.ResultSeparator)

				if event.RelayDistance != "" {
					// relay rows start like "1. 1. Mannschaft…": hide the relay number from the rank walker below
					resultsString = protectRelayNumbers(resultsString)
				}

				for _, cutString := range stg.ResultEndCutStrings {
					resultsString = substr(resultsString, cutString)
				}

				if strings.Index(resultsString, "1.") == 0 {
					rankCount = 1
					rankRepetition = 0
				}

				for resultsString != "" {
					var rs string

					// check what is coming first
					nextRank := strings.Index(resultsString, strconv.Itoa(rankCount+rankRepetition)+".")
					sameRank := strings.Index(resultsString, strconv.Itoa(rankCount)+".")

					if nextRank == -1 && sameRank == -1 { // nextRank = -1; sameRank -1
						rs = resultsString
						resultsString = ""
						// next higher rank
					} else if sameRank == -1 || (nextRank != -1 && nextRank < sameRank) {
						rs = substr(resultsString, strconv.Itoa(rankCount+rankRepetition)+".")
						resultsString = strconv.Itoa(rankCount+rankRepetition) + "# " + substrr(resultsString, strconv.Itoa(rankCount+rankRepetition)+".")
						rankCount += rankRepetition
						rankRepetition = 1
						// still the same rank
					} else {
						rs = substr(resultsString, strconv.Itoa(rankCount)+".")
						resultsString = strconv.Itoa(rankCount) + "# " + substrr(resultsString, strconv.Itoa(rankCount)+".")
						rankRepetition++
					}

					results[event.Number] = append(results[event.Number], unprotectRelayNumbers(strings.Replace(rs, "#", ".", 1)))
				}

			}

			// extract disqualification
			if strings.Contains(ratingString, "disqualifiziert") {
				disqualificationString := substrr(ratingString, "disqualifiziert")

				for _, cutString := range stg.ResultEndCutStrings {
					disqualificationString = substr(disqualificationString, cutString)
				}

				timeRegex := regexp.MustCompile(stg.DisqualificationTimePattern)

				for timeRegex.Match([]byte(disqualificationString)) && disqualificationString != "" {
					disqualificationSplit := timeRegex.Split(disqualificationString, 2)

					var appendString string
					if len(disqualificationSplit) < 2 || disqualificationSplit[1] == "" {
						appendString = disqualificationString
						disqualificationString = ""
					} else {
						appendString = substr(disqualificationString, disqualificationSplit[1])
						disqualificationString = disqualificationSplit[1]
					}

					disqualifications[event.Number] = append(disqualifications[event.Number], appendString)
				}
			}

			// extract dns
			// TODO collect dns starts (not easily possible, won't be done now; use DSV7)
			//if strings.Contains(ratingString, "nicht am Start") {
			//	dnsString := substrr(ratingString, "nicht am Start")
			//
			//	for _, cutString := range stg.ResultEndCutStrings {
			//		dnsString = substr(dnsString, cutString)
			//	}
			//	println("n\t\t" + dnsString)
			//}

			// extract canceled starts
			// TODO collect deregistered starts (not easily possible, won't be done now; use DSV7)
			//if strings.Contains(ratingString, "abgemeldet") {
			//	canceledString := substrr(ratingString, "abgemeldet")
			//
			//	for _, cutString := range stg.ResultEndCutStrings {
			//		canceledString = substr(canceledString, cutString)
			//	}
			//	println("a\t\t" + canceledString)
			//}
		}

	}

	for ev, eventResults := range results {
		println("WK: " + strconv.Itoa(ev))
		event, err := ec.GetEventByMeetingAndNumber(meeting, ev)
		if err != nil {
			importFailed(&stats, fmt.Sprintf("failed to fetch event %d for result import", ev), err)
			continue
		}
		for _, result := range eventResults {

			for _, cutString := range stg.ResultEndCutStrings {
				result = substr(result, cutString)
			}

			resultRegex := regexp.MustCompile(stg.ResultPattern)

			if !resultRegex.Match([]byte(result)) {
				continue
			}

			// result like "7. Vazanska, Aneta2008Plavecký klub Litvínov03:31,06259  50m: 00:48,10 | 100m: 01:43,30 | 150m: 02:38,35"

			rankingSplit := strings.SplitN(result, ".", 2)
			ranking, err := strconv.Atoi(trim(rankingSplit[0]))
			if err != nil {
				unreadable(&stats, fmt.Sprintf("failed to parse ranking for result in event %d with content '%s'", ev, result), err)
				continue
			}

			yearRegex := regexp.MustCompile(stg.YearPattern)
			yearSplit := yearRegex.Split(rankingSplit[1], 2)

			athleteName := trim(yearSplit[0])
			for _, replaceString := range stg.AthleteReplaceStrings {
				athleteName = strings.Replace(athleteName, replaceString, "", -1)
			}
			athleteYearString := trim(substrr(rankingSplit[1], athleteName))
			if len(athleteYearString) < 4 {
				unreadable(&stats, fmt.Sprintf("failed to find year for result e: %d a: %s with content '%s'", ev, athleteName, result), errors.New("unexpected result format"))
				continue
			}
			athleteYearString = athleteYearString[:4]
			athleteYear, err := strconv.Atoi(athleteYearString)
			if err != nil {
				unreadable(&stats, fmt.Sprintf("failed to parse year for result e: %d a: %s with content '%s'", ev, athleteName, athleteYearString), err)
				continue
			}

			swimTimeRegex := regexp.MustCompile(stg.SwimTimePattern)
			swimTimeSplit := swimTimeRegex.Split(rankingSplit[1], 2)
			swimTimeString := trim(substrr(rankingSplit[1], swimTimeSplit[0]))
			if len(swimTimeString) < 8 {
				unreadable(&stats, fmt.Sprintf("failed to find swimtime for result e: %d a: %s with content '%s'", ev, athleteName, result), errors.New("unexpected result format"))
				continue
			}
			swimTimeString = swimTimeString[:8]

			swimTime, err := SwimTimeToDuration(swimTimeString)
			if err != nil {
				unreadable(&stats, fmt.Sprintf("failed to parse swimtime for result e: %d a: %s (%d) with content '%s'", ev, athleteName, athleteYear, swimTimeString), err)
				continue
			}

			athleteTeam := trim(substrr(substr(result, swimTimeString), athleteYearString))

			start := startModel.Start{
				Meeting:         meeting,
				Event:           ev,
				AthleteName:     athleteName,
				AthleteYear:     athleteYear,
				AthleteTeamName: athleteTeam,
				Rank:            ranking,
				Certified:       true,
			}

			if event.RelayDistance != "" {
				start.IsRelay = true
			}

			athleteKey := importedKey{
				event:   start.Event,
				athlete: start.AthleteName,
			}
			if start.IsRelay {
				athleteKey.athlete += "|" + start.AthleteTeamName // every club has a "1. Mannschaft"
			}

			if stg.OncePerEvent && importedAthletes[athleteKey] {
				importWarning(fmt.Sprintf("do not import again: e: %d - %s", athleteKey.event, athleteKey.athlete))
				continue
			}

			fmt.Printf("\t\tResult %d. - %s (%d) %s -> %s\n", start.Rank, start.AthleteName, start.AthleteYear, start.AthleteTeamName, swimTime.String())

			// +===========================+
			//         START IMPORT
			// +===========================+

			stats.Found.Starts++
			if runImport() {
				newStart, c, err := sc.ImportStart(start)
				if err != nil {
					importFailed(&stats, fmt.Sprintf("import start request failed for start e: %d %d. %s (%d)!", start.Event, start.Rank, start.AthleteName, start.AthleteYear), err)
					continue
				}
				if c {
					stats.Created.Starts++
				}
				stats.Imported.Starts++

				start = *newStart

				importedAthletes[athleteKey] = true
			}

			result := startModel.Result{
				Time:       swimTime,
				ResultType: "result_list",
				LapMeters:  event.Distance,
			}

			// +===========================+
			//        RESULT IMPORT
			// +===========================+

			stats.Found.Results++
			if runImport() {
				_, c, err := sc.ImportResult(start, result)
				if err != nil {
					importFailed(&stats, fmt.Sprintf("import result request failed for start %d/%d/%d!", start.Event, start.HeatNumber, start.Lane), err)
					continue
				}
				if c {
					stats.Created.Results++
				}
				stats.Imported.Results++
			}
		}
	}

	// +===========================+
	//       DISQUALIFICATION
	// +===========================+

	for ev, eventDisqualifications := range disqualifications {
		for _, disqualification := range eventDisqualifications {

			start := startModel.Start{
				Meeting:   meeting,
				Event:     ev,
				Certified: true,
			}

			yearRegex := regexp.MustCompile(stg.YearPattern)
			nameSplit := yearRegex.Split(disqualification, 2)
			year := substr(substrr(disqualification, nameSplit[0]), nameSplit[1])
			reasonTime := trim(nameSplit[1])

			reasonSplit := strings.SplitN(reasonTime, stg.ReasonRightSeparator, 2)
			reason := reasonSplit[0]

			// remove team name from reason since might be included
			for _, team := range *teams {
				reason = strings.ReplaceAll(reason, team.Name, "")
				for _, alias := range team.Alias {
					reason = strings.ReplaceAll(reason, alias, "")
				}
			}

			timeHour := 0
			timeMin := 0
			if len(reasonSplit) > 1 {
				timeRegex := regexp.MustCompile(stg.DisqualificationTimePattern)
				beforeTime := timeRegex.Split(reasonSplit[1], 2)
				clockTime := substrr(reasonSplit[1], beforeTime[0])
				if len(clockTime) >= 5 {
					timeHour, _ = strconv.Atoi(clockTime[:2])
					timeMin, _ = strconv.Atoi(clockTime[3:5])
				}
			}

			now := misc.TimeNow()

			clockTime := time.Date(now.Year(), now.Month(), now.Day(), timeHour, timeMin, 0, 0, time.Local)

			start.AthleteName = trim(nameSplit[0])
			start.AthleteYear, _ = strconv.Atoi(trim(year))

			// +===========================+
			//         START IMPORT
			// +===========================+

			stats.Found.Starts++
			if runImport() {
				newStart, c, err := sc.ImportStart(start)
				if err != nil {
					importFailed(&stats, fmt.Sprintf("import start request failed for start e: %d %s (%d)!", start.Event, start.AthleteName, start.AthleteYear), err)
					continue
				}
				if c {
					stats.Created.Starts++
				}
				stats.Imported.Starts++

				start = *newStart
			}

			// +===========================+
			//    DISQUALIFICATION IMPORT
			// +===========================+

			stats.Found.Disqualifications++
			if runImport() {
				_, c, err := dc.ImportDisqualification(start, reason, "disqualified", clockTime)
				if err != nil {
					importFailed(&stats, fmt.Sprintf("import disqualification request failed for %s (%d) - %s (%s)!", start.AthleteName, start.AthleteYear, reason, clockTime), err)
					continue
				}
				if c {
					stats.Created.Disqualifications++
				}
				stats.Imported.Disqualifications++
			}
		}
	}

	return &stats, nil
}

func shouldSkip(s string, skipStrings []string, requiredStrings []string) bool {
	skip := false
	for _, skipString := range skipStrings {
		if strings.Contains(s, skipString) {
			skip = true
			break
		}
	}
	for _, requiredString := range requiredStrings {
		if !strings.Contains(s, requiredString) {
			skip = true
			break
		}
	}
	return skip
}

func SwimTimeToDuration(tm string) (time.Duration, error) {
	tm = strings.Replace(tm, ":", "m", 1)
	tm = strings.Replace(tm, ",", "s", 1)
	tm += "0ms"
	return time.ParseDuration(tm)
}

// relayGenderSuffix matches the gender EasyWK appends to relay names in start lists: "1. Mannschaft (X)"
var relayGenderSuffix = regexp.MustCompile(`\s*\([MWX]\)\s*$`)

// parsePdfDistance parses "100" (distance 100) and relay distances "4x50" (distance 200, relay "4x50")
func parsePdfDistance(distance string) (int, string, error) {
	d, err := strconv.Atoi(distance)
	if err == nil {
		return d, "", nil
	}
	parts := strings.SplitN(strings.ToLower(distance), "x", 2)
	if len(parts) != 2 {
		return 0, "", err
	}
	count, err1 := strconv.Atoi(trim(parts[0]))
	single, err2 := strconv.Atoi(trim(parts[1]))
	if err1 != nil || err2 != nil {
		return 0, distance, nil // keep the relay, even if its distance can't be computed
	}
	return count * single, distance, nil
}

const relayNumberMarker = "\u0000"

// relayNumberPattern finds the relay number in EasyWK relay names ("1. Mannschaft")
var relayNumberPattern = regexp.MustCompile(`([0-9]+)\.(\s*Mannschaft)`)

// protectRelayNumbers replaces the dot in "<n>. Mannschaft" by a marker, so the rank walker of the result list
// only sees the ranks ("1. 1. Mannschaft" -> "1. 1<marker> Mannschaft"); undo with unprotectRelayNumbers
func protectRelayNumbers(s string) string {
	return relayNumberPattern.ReplaceAllString(s, "${1}"+relayNumberMarker+"${2}")
}

func unprotectRelayNumbers(s string) string {
	return strings.ReplaceAll(s, relayNumberMarker, ".")
}
