package model

// TrafficActivity is a live collection summary without targets or request data.
type TrafficActivity struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Phase string `json:"phase"`
}
