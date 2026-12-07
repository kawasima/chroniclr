package decision

// Question is a problem that is decided, possibly more than once over time.
// It holds only the problem's identity and background; the options and
// criteria considered belong to each decision's snapshot.
type Question struct {
	ID         string   `json:"id" yaml:"id"`
	Text       string   `json:"text" yaml:"text" render:"text"`
	Background string   `json:"background,omitempty" yaml:"background,omitempty" render:"text"`
	Recorded   Recorded `json:"recorded" yaml:"recorded"`
}

// Validate has nothing to check beyond the schema.
func (q *Question) Validate() error { return nil }
