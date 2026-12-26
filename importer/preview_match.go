package importer

// The rules by which the services decide whether an imported row belongs to existing data. They have to be the same as in
//   - start-service: service/start_service.go (GetStartFromImport, ImportStart), service/ranking_service.go (matchRanking)
//   - athlete-service: service/matching.go
// A change there belongs here too, otherwise the preview of an import is wrong. The import itself doesn't use them.

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/swimresults/service-core/misc"
	"github.com/swimresults/swimresults-api/go/athleteapi"
	"github.com/swimresults/swimresults-api/go/startapi"
)

// firstNameFirst turns "Muster, Max" into "Max Muster"
func firstNameFirst(name string) string {
	if hasComma, first, last := misc.ExtractNames(name); hasComma {
		return first + " " + last
	}
	return name
}

func hasAlias(aliases []string, alias string) bool {
	for _, a := range aliases {
		if alias != "" && strings.EqualFold(a, alias) {
			return true
		}
	}
	return false
}

// bestRated returns the index of the element with the highest rating above 0 (the first one, if there are several), or -1
func bestRated[T any](elements []T, rate func(T) int) int {
	index, highest := -1, 0
	for i, e := range elements {
		if r := rate(e); r > highest {
			index, highest = i, r
		}
	}
	return index
}

// ---------------------------------------------------------------- clubs

var registeredSuffix = regexp.MustCompile(`(?i)[\s,]+(e\.?\s?V|z\.?\s?s)\.?$`)

func clubKey(name string) string {
	return misc.Aliasify(registeredSuffix.ReplaceAllString(strings.TrimSpace(name), ""))
}

func rateTeam(team athleteapi.Team, name string, dsvId int) int {
	sameId := dsvId != 0 && team.DsvId == dsvId
	otherId := dsvId != 0 && team.DsvId != 0 && team.DsvId != dsvId

	key, teamKey := clubKey(name), clubKey(team.Name)
	sameKey := key != "" && key == teamKey || hasAlias(team.Alias, key) || hasAlias(team.Alias, misc.Aliasify(name))
	similar := key != "" && teamKey != "" && (strings.Contains(key, teamKey) || strings.Contains(teamKey, key))

	switch {
	case strings.EqualFold(team.Name, name) && sameId:
		return 5
	case strings.EqualFold(team.Name, name):
		return 4
	case sameKey && sameId:
		return 3
	case similar && sameId:
		return 2
	case sameKey && !otherId:
		return 1
	}
	return 0
}

// ---------------------------------------------------------------- swimmers

var nameSeparator = regexp.MustCompile(`[\s,-]+`)

func shareNamePart(a string, b string) bool {
	parts := map[string]bool{}
	for _, part := range nameSeparator.Split(strings.ToLower(a), -1) {
		parts[misc.Aliasify(part)] = true
	}
	for _, part := range nameSeparator.Split(strings.ToLower(b), -1) {
		if alias := misc.Aliasify(part); alias != "" && parts[alias] {
			return true
		}
	}
	return false
}

// matchAthlete returns the index of the swimmer: by DSV id with a fitting name, else by the whole name and the year
func matchAthlete(athletes []athleteapi.Athlete, wanted athleteapi.Athlete) int {
	if wanted.DsvId != 0 {
		i := bestRated(athletes, func(a athleteapi.Athlete) int {
			switch {
			case a.DsvId != wanted.DsvId, a.Year != wanted.Year && a.Year != 0 && wanted.Year != 0:
				return 0
			case misc.Aliasify(a.Name) == misc.Aliasify(wanted.Name):
				return 2
			case shareNamePart(a.Name, wanted.Name):
				return 1
			}
			return 0
		})
		if i >= 0 {
			return i
		}
	}

	name := firstNameFirst(wanted.Name)
	alias := misc.Aliasify(name)
	sameName := func(a athleteapi.Athlete) bool {
		return strings.EqualFold(a.Name, name) || hasAlias(a.Alias, alias)
	}
	i := bestRated(athletes, func(a athleteapi.Athlete) int {
		switch {
		case a.Year != wanted.Year || !sameName(a):
			return 0
		case strings.EqualFold(a.Name, name):
			return 2
		}
		return 1
	})
	if i >= 0 {
		return i
	}

	team := wanted.Team.Identifier
	possible := -1
	for i, a := range athletes {
		if sameName(a) && (a.Year == 0 || wanted.Year == 0) && (a.Team.Identifier == team || wanted.Year == 0 && isZeroID(team)) {
			if possible >= 0 {
				return -1
			}
			possible = i
		}
	}
	return possible
}

// ---------------------------------------------------------------- starts

func sameTeam(a, b startapi.Start) bool {
	return !isZeroID(a.AthleteTeam) && a.AthleteTeam == b.AthleteTeam ||
		b.AthleteTeamName != "" && strings.EqualFold(a.AthleteTeamName, b.AthleteTeamName)
}

// matchStartByName finds the start of a swimmer among the starts of one event
func matchStartByName(starts []*previewStart, wanted startapi.Start) *previewStart {
	name := firstNameFirst(wanted.AthleteName)
	alias := misc.Aliasify(name)

	var best *previewStart
	highest := 0
	var withoutYear []*previewStart
	for _, s := range starts {
		candidate := s.now
		if candidate.IsRelay || !strings.EqualFold(candidate.AthleteName, name) && (alias == "" || candidate.AthleteAlias != alias) {
			continue
		}
		same := sameTeam(candidate, wanted)
		if candidate.AthleteYear != wanted.AthleteYear {
			if same && (candidate.AthleteYear == 0 || wanted.AthleteYear == 0) {
				withoutYear = append(withoutYear, s)
			}
			continue
		}
		rating := 1
		if same {
			rating += 2
		}
		if strings.EqualFold(candidate.AthleteName, name) {
			rating++
		}
		if rating > highest {
			best, highest = s, rating
		}
	}
	if best == nil && len(withoutYear) == 1 {
		return withoutYear[0]
	}
	return best
}

// ---------------------------------------------------------------- rankings

// matchRanking returns the index of the ranking of one event that the imported ranking describes, or -1
func matchRanking(candidates []startapi.Ranking, ranking startapi.Ranking, allowAges bool) int {
	find := func(fits func(startapi.Ranking) bool) int {
		for i, c := range candidates {
			if c.Event == ranking.Event && fits(c) {
				return i
			}
		}
		return -1
	}
	compatible := func(c startapi.Ranking) bool {
		return gendersCompatible(c.Gender, ranking.Gender) &&
			(c.LenexId == "" || ranking.LenexId == "" || c.LenexId == ranking.LenexId) &&
			(c.DsvId == "" || ranking.DsvId == "" || c.DsvId == ranking.DsvId)
	}

	if ranking.LenexId != "" {
		if i := find(func(c startapi.Ranking) bool { return c.LenexId == ranking.LenexId }); i >= 0 {
			return i
		}
	}
	if ranking.DsvId != "" {
		if i := find(func(c startapi.Ranking) bool { return c.DsvId == ranking.DsvId }); i >= 0 {
			return i
		}
	}
	if ranking.Name != "" {
		if i := find(func(c startapi.Ranking) bool { return c.Name == ranking.Name && compatible(c) }); i >= 0 {
			return i
		}
	}
	if !allowAges {
		return -1
	}
	return find(func(c startapi.Ranking) bool {
		return compatible(c) && rankingYear(c.MinAge) == rankingYear(ranking.MinAge) && rankingYear(c.MaxAge) == rankingYear(ranking.MaxAge) &&
			(ranking.Name == "" || c.Name == "" || c.Name == rankingYears(c))
	})
}

func gendersCompatible(a string, b string) bool {
	return a == "" || a == "UNSET" || b == "" || b == "UNSET" || a == b
}

func rankingYear(s string) int {
	year, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || year < 0 {
		return 0
	}
	return year
}

// rankingYears is the name a ranking gets if the file has none
func rankingYears(ranking startapi.Ranking) string {
	if !ranking.IsYear {
		return ""
	}
	youngest, oldest := rankingYear(ranking.MinAge), rankingYear(ranking.MaxAge)
	switch {
	case youngest == 0 && oldest == 0:
		return "Offene Wertung"
	case youngest == oldest:
		return "Jahrgang " + strconv.Itoa(youngest)
	case oldest == 0:
		return "Jahrgang " + strconv.Itoa(youngest) + " und älter"
	case youngest == 0:
		return "Jahrgang " + strconv.Itoa(oldest) + " und jünger"
	default:
		return "Jahrgänge " + strconv.Itoa(oldest) + "–" + strconv.Itoa(youngest)
	}
}
