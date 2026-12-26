package model

type AlgeActionRequest struct {
	Password string `json:"password"`
	Action   string `json:"action"`          // START, LANE, STOP
	Event    int    `json:"event,omitempty"` // with START; since SRM 1.1 with every action
	Heat     int    `json:"heat,omitempty"`
	Lane     int    `json:"lane,omitempty"`
	Meter    int    `json:"meter,omitempty"`
	Time     int    `json:"time,omitempty"`
	Finished string `json:"finished,omitempty"`
	Age      int64  `json:"age,omitempty"` // milliseconds since it happened, if the request was sent later
}
