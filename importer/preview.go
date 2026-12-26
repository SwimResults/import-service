package importer

// Preview of an import: the importers run unchanged, but write to a copy of the meeting's data instead of the services.
// Afterwards the copy is compared with the state before. Nothing here may send anything but GET requests.

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	importModel "github.com/swimresults/import-service/model"
	"github.com/swimresults/service-core/misc"
	"github.com/swimresults/swimresults-api/go/athleteapi"
	"github.com/swimresults/swimresults-api/go/meetingapi"
	"github.com/swimresults/swimresults-api/go/startapi"
)

// Preview returns what importing the file would change
func Preview(r importModel.ImportFileRequest, settings importModel.ImportSetting) (*importModel.ImportPreview, error) {
	p, err := loadPreview(r.Meeting)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPreviewData, err)
	}

	s := p.services()
	var stats *importModel.ImportFileStats
	switch r.FileExtension + " " + r.FileType {
	case "DSV DEFINITION":
		stats, err = s.importDsvDefinitionFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents)
	case "DSV RESULT_LIST":
		stats, err = s.importDsvResultFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents)
	case "PDF START_LIST":
		stats, err = s.importPdfStartListFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfStartListSettings)
	case "PDF RESULT_LIST":
		stats, err = s.importPdfResultListFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfResultListSettings)
	case "PDF_TXT START_LIST":
		stats, err = s.importPdfStartList(r.Text, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfStartListSettings)
	case "PDF_TXT RESULT_LIST":
		stats, err = s.importPdfResultList(r.Text, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfResultListSettings)
	default:
		if r.FileExtension != "LEF" {
			return nil, fmt.Errorf("unknown file type (%s, %s)", r.FileExtension, r.FileType)
		}
		stats, err = s.importLenexFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents, r.Features, settings, nil)
	}
	if err != nil {
		return nil, err
	}
	return p.report(stats), nil
}

// ErrPreviewData: the current data of the meeting could not be read
var ErrPreviewData = fmt.Errorf("could not read the data of the meeting")

// preview is the copy of the meeting's data. Lenex swimmers are imported in parallel, so every access takes the lock.
type preview struct {
	mu      sync.Mutex
	meeting string
	nextId  int

	events   map[int]*previewEvent
	heats    map[[2]int]*previewHeat // event and number
	starts   map[int][]*previewStart // by event, in the order of start-service
	rankings []startapi.Ranking
	teams    []athleteapi.Team
	athletes []athleteapi.Athlete

	styles map[string]error // styles that were already looked up
	notes  previewNotes
}

type previewNotes struct {
	newTeams, newAthletes []string
	newRankings           map[int][]string
}

type previewEvent struct {
	event  meetingapi.Event
	isNew  bool
	inFile bool
}

type previewHeat struct {
	before *time.Time // nil: new
	now    startapi.Heat
}

type previewStart struct {
	before *startapi.Start // nil: new
	now    startapi.Start
	inFile bool
}

func (p *preview) services() services {
	return services{ec: p, hc: p, sc: p, dc: p, rc: p, ac: p, tc: p}
}

func (p *preview) id() string {
	p.nextId++
	return fmt.Sprintf("%024x", p.nextId) // looks like an id of the database, but far too small to be one
}

// ---------------------------------------------------------------- current data

// read runs a GET request and returns its data; "not found" is no data
func read[T any](status int, data *[]T, err error, what string) ([]T, error) {
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusNotFound:
		return nil, nil
	case status != http.StatusOK:
		return nil, &StatusError{Request: "get " + what, Status: status}
	case data == nil: // "null"
		return nil, nil
	}
	return *data, nil
}

func loadPreview(meeting string) (*preview, error) {
	p := &preview{meeting: meeting, events: map[int]*previewEvent{}, heats: map[[2]int]*previewHeat{},
		starts: map[int][]*previewStart{}, styles: map[string]error{}, notes: previewNotes{newRankings: map[int][]string{}}}

	c, cancel := ctx()
	defer cancel()

	eventRes, err := ec.c.GetEventsByMeetIdWithResponse(c, meeting)
	if err != nil {
		return nil, err
	}
	events, err := read(eventRes.StatusCode(), eventRes.JSON200, err, "events")
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		p.events[e.Number] = &previewEvent{event: e}
	}

	heatRes, err := hc.c.GetHeatsByMeetingWithResponse(c, meeting)
	if err != nil {
		return nil, err
	}
	heats, err := read(heatRes.StatusCode(), heatRes.JSON200, err, "heats")
	if err != nil {
		return nil, err
	}
	for _, h := range heats {
		start := h.StartEstimation
		p.heats[[2]int{h.Event, h.Number}] = &previewHeat{before: &start, now: h}
	}

	startRes, err := sc.c.GetStartsByMeetingWithResponse(c, meeting)
	if err != nil {
		return nil, err
	}
	starts, err := read(startRes.StatusCode(), startRes.JSON200, err, "starts")
	if err != nil {
		return nil, err
	}
	for _, s := range starts {
		before := s
		s.Results, s.Ranks = slices.Clone(s.Results), slices.Clone(s.Ranks)
		p.starts[s.Event] = append(p.starts[s.Event], &previewStart{before: &before, now: s})
	}

	rankingRes, err := rc.c.GetRankingsByMeetingWithResponse(c, meeting)
	if err != nil {
		return nil, err
	}
	if p.rankings, err = read(rankingRes.StatusCode(), rankingRes.JSON200, err, "rankings"); err != nil {
		return nil, err
	}

	teams, _, err := tc.GetTeamsByMeeting(meeting)
	if err != nil {
		return nil, err
	}
	if teams != nil {
		p.teams = *teams
	}
	p.athletes, err = ac.GetAthletesByMeeting(meeting)
	return p, err
}

// ---------------------------------------------------------------- events, heats, rankings

func (p *preview) ImportEvent(event meetingapi.Event, styleName string, _ int) (*meetingapi.Event, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, found := p.events[event.Number]; found {
		existing.inFile = true
		return &existing.event, false, nil
	}
	if err := p.checkStyle(styleName); err != nil {
		return nil, false, err
	}
	event.Identifier = p.id()
	p.events[event.Number] = &previewEvent{event: event, isNew: true, inFile: true}
	return &event, true, nil
}

// checkStyle: an event with an unknown style can't be created
func (p *preview) checkStyle(name string) error {
	if err, known := p.styles[name]; known {
		return err
	}
	c, cancel := ctx()
	defer cancel()
	res, err := ec.c.GetStyleByNameWithResponse(c, name)
	if err != nil {
		return err
	}
	if res.StatusCode() != http.StatusOK {
		err = fmt.Errorf("unknown style '%s'", name)
	}
	p.styles[name] = err
	return err
}

func (p *preview) GetEventByMeetingAndNumber(_ string, number int) (*meetingapi.Event, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, found := p.events[number]; found {
		return &existing.event, nil
	}
	return nil, fmt.Errorf("there is no event %d", number)
}

func (p *preview) ImportHeat(heat startapi.Heat) (*startapi.Heat, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if heat.Event == 0 || heat.Number == 0 {
		return nil, false, fmt.Errorf("event or number of the heat is missing")
	}
	key := [2]int{heat.Event, heat.Number}
	existing, found := p.heats[key]
	if !found {
		heat.Identifier = p.id()
		p.heats[key] = &previewHeat{now: heat}
		return &heat, true, nil
	}
	// midnight stands for "no time"
	if t := heat.StartEstimation; !t.IsZero() && (t.Hour() != 0 || t.Minute() != 0) {
		existing.now.StartEstimation = t
	}
	updated := existing.now
	return &updated, false, nil
}

func (p *preview) ImportRanking(ranking startapi.Ranking) (*startapi.Ranking, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := matchRanking(p.rankings, ranking, true); i >= 0 {
		existing := &p.rankings[i]
		if ranking.Name != "" {
			existing.Name = ranking.Name
		}
		if ranking.Gender != "" && ranking.Gender != "UNSET" {
			existing.Gender = ranking.Gender
		}
		if ranking.LenexId != "" {
			existing.LenexId = ranking.LenexId
		}
		if ranking.DsvId != "" {
			existing.DsvId = ranking.DsvId
		}
		updated := *existing
		return &updated, false, nil
	}
	ranking.Identifier = p.id()
	if ranking.Name == "" {
		ranking.Name = rankingYears(ranking)
	}
	p.rankings = append(p.rankings, ranking)
	p.notes.newRankings[ranking.Event] = append(p.notes.newRankings[ranking.Event], ranking.Name)
	return &ranking, true, nil
}

// ---------------------------------------------------------------- clubs and swimmers

func (p *preview) ImportTeam(team athleteapi.Team, _ string) (*athleteapi.Team, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := bestRated(p.teams, func(t athleteapi.Team) int { return rateTeam(t, team.Name, team.DsvId) }); i >= 0 {
		existing := p.teams[i]
		return &existing, false, nil
	}
	team.Identifier = p.id()
	team.Alias = []string{misc.Aliasify(team.Name)}
	p.teams = append(p.teams, team)
	p.notes.newTeams = append(p.notes.newTeams, team.Name)
	return &team, true, nil
}

func (p *preview) GetTeamsByMeeting(string) (*[]athleteapi.Team, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	teams := slices.Clone(p.teams)
	return &teams, len(teams) > 0, nil
}

func (p *preview) ImportAthlete(athlete athleteapi.Athlete, _ string) (*athleteapi.Athlete, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if athlete.Team.Name == "" && athlete.Team.DsvId == 0 && isZeroID(athlete.Team.Identifier) {
		return nil, false, fmt.Errorf("no team set in import")
	}
	if i := matchAthlete(p.athletes, athlete); i >= 0 {
		if !isZeroID(athlete.Team.Identifier) {
			p.athletes[i].Team.Identifier = athlete.Team.Identifier
		}
		existing := p.athletes[i]
		return &existing, false, nil
	}
	if isZeroID(athlete.Team.Identifier) {
		if i := bestRated(p.teams, func(t athleteapi.Team) int { return rateTeam(t, athlete.Team.Name, athlete.Team.DsvId) }); i >= 0 {
			athlete.Team = p.teams[i]
		}
	}
	athlete.Identifier = p.id()
	athlete.Name = firstNameFirst(athlete.Name)
	athlete.Alias = []string{misc.Aliasify(athlete.Name)}
	p.athletes = append(p.athletes, athlete)
	p.notes.newAthletes = append(p.notes.newAthletes, fmt.Sprintf("%s (%d)", athlete.Name, athlete.Year))
	return &athlete, true, nil
}

// ---------------------------------------------------------------- starts

func (p *preview) findStart(wanted startapi.Start) (*previewStart, error) {
	starts := p.starts[wanted.Event]
	first := func(fits func(startapi.Start) bool) *previewStart {
		for _, s := range starts {
			if fits(s.now) {
				return s
			}
		}
		return nil
	}

	if !isZeroID(wanted.Identifier) {
		if s := first(func(s startapi.Start) bool { return s.Identifier == wanted.Identifier }); s != nil {
			return s, nil
		}
		return nil, fmt.Errorf("start not found")
	}
	if wanted.HeatNumber != 0 && wanted.Lane > 0 {
		if s := first(func(s startapi.Start) bool { return s.HeatNumber == wanted.HeatNumber && s.Lane == wanted.Lane }); s != nil {
			return s, nil
		}
	}
	if wanted.AthleteName == "" {
		return nil, fmt.Errorf("name is missing")
	}
	if wanted.IsRelay {
		return first(func(s startapi.Start) bool {
			return s.IsRelay && s.AthleteName == wanted.AthleteName &&
				(!isZeroID(wanted.AthleteTeam) && s.AthleteTeam == wanted.AthleteTeam ||
					wanted.AthleteTeamName != "" && s.AthleteTeamName == wanted.AthleteTeamName ||
					isZeroID(wanted.AthleteTeam) && !isZeroID(s.AthleteTeam) && s.AthleteTeam == p.teamId(wanted.AthleteTeamName))
		}), nil
	}
	if wanted.AthleteMeetingId != 0 {
		if s := first(func(s startapi.Start) bool { return s.AthleteMeetingId == wanted.AthleteMeetingId }); s != nil {
			return s, nil
		}
	}
	if s := matchStartByName(starts, wanted); s != nil {
		return s, nil
	}
	// the name may be written differently in the start
	if i := matchAthlete(p.athletes, athleteapi.Athlete{Name: wanted.AthleteName, Year: wanted.AthleteYear}); i >= 0 {
		return first(func(s startapi.Start) bool { return s.Athlete == p.athletes[i].Identifier }), nil
	}
	return nil, nil
}

func (p *preview) teamId(name string) string {
	if i := bestRated(p.teams, func(t athleteapi.Team) int { return rateTeam(t, name, 0) }); i >= 0 {
		return p.teams[i].Identifier
	}
	return ""
}

func (p *preview) ImportStart(start startapi.Start) (*startapi.Start, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	existing, err := p.findStart(start)
	if err != nil {
		return nil, false, err
	}
	if !start.IsRelay {
		start.AthleteName = firstNameFirst(start.AthleteName)
	}

	if existing == nil {
		if start.AthleteTeamName == "" {
			return nil, false, fmt.Errorf("there is no start of '%s', and a new one needs a club", start.AthleteName)
		}
		if !start.IsRelay && isZeroID(start.Athlete) {
			if err := p.lookUpAthlete(&start); err != nil {
				return nil, false, err
			}
		}
		if isZeroID(start.AthleteTeam) {
			if err := p.lookUpTeam(&start); err != nil {
				return nil, false, err
			}
		}
		ranks := start.Ranks
		start.Ranks = nil
		if err := p.mergeRanks(&start, ranks); err != nil {
			return nil, false, err
		}
		start.Identifier = p.id()
		start.AthleteAlias = misc.Aliasify(start.AthleteName)
		added := &previewStart{now: start, inFile: true}
		p.starts[start.Event] = append(p.starts[start.Event], added)
		created := added.now
		return &created, true, nil
	}

	existing.inFile = true
	now := existing.now
	if !start.IsRelay && isZeroID(start.Athlete) && start.AthleteName != "" && start.AthleteYear != 0 &&
		(now.AthleteName != start.AthleteName || now.AthleteYear != start.AthleteYear || isZeroID(now.Athlete)) {
		if err := p.lookUpAthlete(&start); err != nil {
			return nil, false, err
		}
	}
	if isZeroID(start.AthleteTeam) && start.AthleteTeamName != "" && (now.AthleteTeamName != start.AthleteTeamName || isZeroID(now.AthleteTeam)) {
		if err := p.lookUpTeam(&start); err != nil {
			return nil, false, err
		}
	}
	setIf(&now.AthleteMeetingId, start.AthleteMeetingId)
	setIf(&now.AthleteName, start.AthleteName)
	if start.AthleteName != "" && !start.IsRelay {
		now.AthleteAlias = misc.Aliasify(start.AthleteName)
	}
	setIf(&now.AthleteTeamName, start.AthleteTeamName)
	setIf(&now.AthleteYear, start.AthleteYear)
	setIf(&now.Lane, start.Lane)
	setIf(&now.HeatNumber, start.HeatNumber)
	setIf(&now.Points, start.Points)
	setIf(&now.Style, start.Style)
	setIf(&now.Rank, start.Rank)
	if !isZeroID(start.Athlete) {
		now.Athlete = start.Athlete
	}
	if !isZeroID(start.AthleteTeam) {
		now.AthleteTeam = start.AthleteTeam
	}
	now.Ranks = slices.Clone(now.Ranks)
	if err := p.mergeRanks(&now, start.Ranks); err != nil {
		return nil, false, err
	}
	existing.now = now
	return &now, false, nil
}

func setIf[T comparable](field *T, value T) {
	var empty T
	if value != empty {
		*field = value
	}
}

// lookUpAthlete and lookUpTeam find the swimmer and club of a row without ids, like start-service does. Those that don't take
// part in the meeting yet are only known to athlete-service.
func (p *preview) lookUpAthlete(start *startapi.Start) error {
	if i := matchAthlete(p.athletes, athleteapi.Athlete{Name: start.AthleteName, Year: start.AthleteYear}); i >= 0 {
		start.Athlete = p.athletes[i].Identifier
		return nil
	}
	c, cancel := ctx()
	defer cancel()
	res, err := ac.c.GetAthleteByNameAndYearWithResponse(c, &athleteapi.GetAthleteByNameAndYearParams{Name: &start.AthleteName, Year: &start.AthleteYear})
	if err != nil {
		return err
	}
	if res.JSON200 == nil {
		return fmt.Errorf("swimmer '%s' (%d) not found", start.AthleteName, start.AthleteYear)
	}
	start.Athlete = res.JSON200.Identifier
	return nil
}

func (p *preview) lookUpTeam(start *startapi.Start) error {
	if start.AthleteTeam = p.teamId(start.AthleteTeamName); start.AthleteTeam != "" {
		return nil
	}
	c, cancel := ctx()
	defer cancel()
	res, err := tc.c.GetTeamByNameWithResponse(c, &athleteapi.GetTeamByNameParams{Name: &start.AthleteTeamName})
	if err != nil {
		return err
	}
	if res.JSON200 == nil {
		return fmt.Errorf("club '%s' not found", start.AthleteTeamName)
	}
	start.AthleteTeam = res.JSON200.Identifier
	return nil
}

// mergeRanks adds the places by ranking; the start's own place becomes the best one
func (p *preview) mergeRanks(start *startapi.Start, ranks []startapi.Rank) error {
	for _, rank := range ranks {
		if isZeroID(rank.RankingId) {
			rank.RankingId = rank.Ranking.Identifier
		}
		if isZeroID(rank.RankingId) {
			wanted := rank.Ranking
			wanted.Event = start.Event
			i := matchRanking(p.rankings, wanted, false)
			if i < 0 {
				return fmt.Errorf("ranking of place %d not found", rank.Rank)
			}
			rank.RankingId = p.rankings[i].Identifier
		}
		rank.Rank = max(rank.Rank, 0)
		if i := slices.IndexFunc(start.Ranks, func(r startapi.Rank) bool { return r.RankingId == rank.RankingId }); i >= 0 {
			start.Ranks[i].Rank = rank.Rank
		} else {
			start.Ranks = append(start.Ranks, rank)
		}
	}
	if best := bestPlace(start.Ranks); best > 0 {
		start.Rank = best
	}
	return nil
}

func (p *preview) ImportResult(start startapi.Start, result startapi.Result) (*startapi.Result, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	existing, err := p.findStart(start)
	if err != nil {
		return nil, false, err
	}
	if existing == nil {
		return nil, false, fmt.Errorf("start not found")
	}
	existing.inFile = true
	result.AddedAt = time.Now()
	for i, r := range existing.now.Results {
		if r.ResultType == result.ResultType && r.LapMeters == result.LapMeters {
			existing.now.Results[i] = result
			return &result, false, nil
		}
	}
	existing.now.Results = append(existing.now.Results, result)
	return &result, true, nil
}

func (p *preview) ImportDisqualification(start startapi.Start, reason string, disqType string, at time.Time) (*startapi.Disqualification, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	existing, err := p.findStart(start)
	if err != nil {
		return nil, false, err
	}
	if existing == nil {
		return nil, false, fmt.Errorf("start not found")
	}
	existing.inFile = true
	disqualification := startapi.Disqualification{Identifier: p.id(), Type: disqType, Reason: reason, AnnouncementTime: at}
	existing.now.Disqualification = disqualification
	return &disqualification, true, nil
}

// ---------------------------------------------------------------- report

func (p *preview) report(stats *importModel.ImportFileStats) *importModel.ImportPreview {
	r := &importModel.ImportPreview{Events: []importModel.PreviewEvent{}, NewTeams: sorted(p.notes.newTeams),
		NewAthletes: sorted(p.notes.newAthletes), Problems: []string{}, UnreadableRows: []string{}}
	if stats != nil {
		r.Failed, r.Problems = stats.Failed, append(r.Problems, stats.Problems...)
		r.Unreadable, r.UnreadableRows = stats.Unreadable, append(r.UnreadableRows, stats.UnreadableRows...)
	}

	events := map[int]*importModel.PreviewEvent{}
	event := func(number int) *importModel.PreviewEvent {
		if events[number] == nil {
			events[number] = &importModel.PreviewEvent{Number: number, NewRankings: []string{}, Heats: []importModel.PreviewHeat{},
				Starts: []importModel.PreviewStart{}, NotInFile: []importModel.PreviewStart{}}
		}
		return events[number]
	}

	for number, e := range p.events {
		if e.inFile {
			event(number).New = e.isNew
		}
	}
	for number, names := range p.notes.newRankings {
		event(number).NewRankings = names
	}
	for key, h := range p.heats {
		switch {
		case h.before == nil:
			event(key[0]).NewHeats++
		case !h.before.Equal(h.now.StartEstimation):
			e := event(key[0])
			e.Heats = append(e.Heats, importModel.PreviewHeat{Number: key[1], Old: heatTime(*h.before), New: heatTime(h.now.StartEstimation)})
		}
	}
	for number, starts := range p.starts {
		if !slices.ContainsFunc(starts, func(s *previewStart) bool { return s.inFile }) {
			continue // the file has no starts of this event
		}
		e := event(number)
		for _, s := range starts {
			row := s.describe(p.rankings)
			switch {
			case !s.inFile:
				e.NotInFile = append(e.NotInFile, row)
			case !row.New && len(row.Changes) == 0:
				e.Unchanged++
			default:
				if row.OtherPerson {
					e.OtherPerson++
				}
				e.Starts = append(e.Starts, row)
			}
		}
	}

	for _, e := range events {
		slices.SortFunc(e.Heats, func(a, b importModel.PreviewHeat) int { return cmp.Compare(a.Number, b.Number) })
		slices.SortFunc(e.Starts, comparePreviewStarts)
		slices.SortFunc(e.NotInFile, comparePreviewStarts)
		r.Events = append(r.Events, *e)
	}
	slices.SortFunc(r.Events, func(a, b importModel.PreviewEvent) int { return cmp.Compare(a.Number, b.Number) })
	return r
}

func sorted(texts []string) []string {
	return append([]string{}, slices.Sorted(slices.Values(texts))...)
}

func comparePreviewStarts(a, b importModel.PreviewStart) int {
	return cmp.Or(cmp.Compare(a.Heat, b.Heat), cmp.Compare(a.Lane, b.Lane), strings.Compare(a.Name, b.Name), strings.Compare(a.Team, b.Team))
}

func heatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// describe compares the start with the state before
func (s *previewStart) describe(rankings []startapi.Ranking) importModel.PreviewStart {
	shown, before := s.now, startapi.Start{}
	if s.before != nil {
		shown, before = *s.before, *s.before
	}
	row := importModel.PreviewStart{Heat: shown.HeatNumber, Lane: shown.Lane, Name: shown.AthleteName, Year: shown.AthleteYear,
		Team: shown.AthleteTeamName, New: s.before == nil, Changes: []importModel.PreviewChange{}}
	change := func(field, detail, old, new string) {
		if old != new {
			row.Changes = append(row.Changes, importModel.PreviewChange{Field: field, Detail: detail, Old: old, New: new})
		}
	}

	if !row.New { // of a new start they are already in the row
		change(importModel.FieldName, "", before.AthleteName, s.now.AthleteName)
		change(importModel.FieldYear, "", number(before.AthleteYear), number(s.now.AthleteYear))
		change(importModel.FieldTeam, "", before.AthleteTeamName, s.now.AthleteTeamName)
		change(importModel.FieldHeat, "", number(before.HeatNumber), number(s.now.HeatNumber))
		change(importModel.FieldLane, "", number(before.Lane), number(s.now.Lane))
		sameName := misc.Aliasify(before.AthleteName) == misc.Aliasify(s.now.AthleteName)
		if before.IsRelay {
			row.OtherPerson = !sameName || clubKey(before.AthleteTeamName) != clubKey(s.now.AthleteTeamName) && before.AthleteTeam != s.now.AthleteTeam
		} else {
			row.OtherPerson = before.AthleteName != "" && !sameName && !shareNamePart(before.AthleteName, s.now.AthleteName) ||
				before.AthleteYear != 0 && before.AthleteYear != s.now.AthleteYear && !sameName
		}
	}

	change(importModel.FieldStyle, "", before.Style, s.now.Style)
	change(importModel.FieldRegistration, "", swimTime(timeOf(before, "registration", 0)), swimTime(timeOf(s.now, "registration", 0)))
	oldTime, newTime := swimTime(shownTime(before)), swimTime(shownTime(s.now))
	change(importModel.FieldTime, "", oldTime, newTime)
	if oldTime != "" && oldTime == newTime && !hasResult(before, "result_list") && hasResult(s.now, "result_list") {
		row.Changes = append(row.Changes, importModel.PreviewChange{Field: importModel.FieldTimeConfirmed, Old: oldTime, New: newTime})
	}
	var meters []int
	for _, r := range s.now.Results {
		if r.ResultType == "lap" {
			meters = append(meters, r.LapMeters)
		}
	}
	slices.Sort(meters)
	for _, m := range slices.Compact(meters) {
		change(importModel.FieldLap, strconv.Itoa(m), swimTime(timeOf(before, "lap", m)), swimTime(timeOf(s.now, "lap", m)))
	}
	change(importModel.FieldDisqualification, "", disqualificationText(before), disqualificationText(s.now))

	if len(s.now.Ranks) == 0 {
		change(importModel.FieldPlace, "", number(before.Rank), number(s.now.Rank))
	}
	for _, rank := range s.now.Ranks {
		old := 0
		if i := slices.IndexFunc(before.Ranks, func(r startapi.Rank) bool { return r.RankingId == rank.RankingId }); i >= 0 {
			old = before.Ranks[i].Rank
		}
		name := ""
		if i := slices.IndexFunc(rankings, func(r startapi.Ranking) bool { return r.Identifier == rank.RankingId }); i >= 0 {
			name = rankings[i].Name
		}
		change(importModel.FieldPlace, name, number(old), number(rank.Rank))
	}
	change(importModel.FieldPoints, "", number(before.Points), number(s.now.Points))
	return row
}

func number(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func hasResult(start startapi.Start, resultType string) bool {
	return slices.ContainsFunc(start.Results, func(r startapi.Result) bool { return r.ResultType == resultType })
}

func timeOf(start startapi.Start, resultType string, meters int) time.Duration {
	for _, r := range start.Results {
		if r.ResultType == resultType && (meters == 0 || r.LapMeters == meters) {
			return r.Time
		}
	}
	return 0
}

// shownTime is the final time the apps show: the one stored last
func shownTime(start startapi.Start) time.Duration {
	var latest startapi.Result
	for _, r := range start.Results {
		if (r.ResultType == "result_list" || r.ResultType == "livetiming_result") && (latest.Time == 0 || r.AddedAt.After(latest.AddedAt)) {
			latest = r
		}
	}
	return latest.Time
}

func swimTime(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	h := int(d / (10 * time.Millisecond))
	return fmt.Sprintf("%d:%02d,%02d", h/6000, h/100%60, h%100)
}

func disqualificationText(start startapi.Start) string {
	d := start.Disqualification
	if d.Type != "" && d.Reason != "" {
		return d.Type + ": " + d.Reason
	}
	return d.Type + d.Reason
}
