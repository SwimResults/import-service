package model

// ImportPreview is what an import would change. Values are texts for people; times of a heat are RFC 3339.
type ImportPreview struct {
	Events      []PreviewEvent `json:"events"`       // the events of the file, by number
	NewTeams    []string       `json:"new_teams"`    // clubs that take part in the meeting for the first time
	NewAthletes []string       `json:"new_athletes"` // swimmers that take part in the meeting for the first time
	Failed      int            `json:"failed"`       // rows that could not be imported
	Problems    []string       `json:"problems"`     // description of the first ones

	Unreadable     int      `json:"unreadable"`      // rows of a PDF that could not be read
	UnreadableRows []string `json:"unreadable_rows"` // description of the first ones
}

type PreviewEvent struct {
	Number      int            `json:"number"`
	New         bool           `json:"new"`
	NewRankings []string       `json:"new_rankings"`
	NewHeats    int            `json:"new_heats"`
	Heats       []PreviewHeat  `json:"heats"`         // heats that get another start time
	Starts      []PreviewStart `json:"starts"`        // new and changed starts
	Unchanged   int            `json:"unchanged"`     // starts of the file that are already the same
	NotInFile   []PreviewStart `json:"not_in_file"`   // starts of the meeting that aren't in the file; they stay
	OtherPerson int            `json:"other_persons"` // changed starts that would belong to somebody else
}

type PreviewHeat struct {
	Number int    `json:"number"`
	Old    string `json:"old"`
	New    string `json:"new"`
}

// PreviewStart describes the start as it is now, or as it would be if it's new
type PreviewStart struct {
	Heat        int             `json:"heat"`
	Lane        int             `json:"lane"`
	Name        string          `json:"name"`
	Year        int             `json:"year"`
	Team        string          `json:"team"`
	New         bool            `json:"new"`
	OtherPerson bool            `json:"other_person"` // the start would be given to another swimmer
	Changes     []PreviewChange `json:"changes"`
}

// Fields of a PreviewChange
const (
	FieldName             = "name"
	FieldYear             = "year"
	FieldTeam             = "team"
	FieldHeat             = "heat"
	FieldLane             = "lane"
	FieldStyle            = "style" // key like BACKSTROKE
	FieldRegistration     = "registration"
	FieldTime             = "time"           // the final time that is shown
	FieldTimeConfirmed    = "time_confirmed" // the time of the live timing becomes official, unchanged
	FieldLap              = "lap"            // detail: meters
	FieldPlace            = "place"          // detail: name of the ranking
	FieldPoints           = "points"
	FieldDisqualification = "disqualification" // "type" or "type: reason"
)

type PreviewChange struct {
	Field  string `json:"field"`
	Detail string `json:"detail,omitempty"`
	Old    string `json:"old"` // empty: there was nothing
	New    string `json:"new"`
}
