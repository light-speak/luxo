package contract

// Exchange stores a semantically verified fixture request and its exact wire body.
// Replaying it measures server/transport work, not client SDK encoding or decoding.
type Exchange struct {
	Name     string              `json:"name"`
	Path     string              `json:"path"`
	Headers  map[string][]string `json:"headers"`
	Request  []byte              `json:"request"`
	Response []byte              `json:"response"`
	Status   int                 `json:"status"`
}
