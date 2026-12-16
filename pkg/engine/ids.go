package engine

import "fmt"

// The IDs an engine gives its objects. Each is an opaque string: compare
// and store it, but never parse it, since the engine may change how it
// makes them. Distinct types keep one kind of ID from being passed as
// another.
type (
	RunID      string
	PlanID     string
	DecisionID string
	ApprovalID string
	ProjectID  string
	TaskID     string
	// Cursor is where a stream or a page is up to. The empty cursor is the
	// start of a run's events or of a list of runs, and now for Changes,
	// which then sends only what changes from the call on.
	Cursor string
)

// OperationID names one request that changes state or spends money, so
// sending it again returns what the first one did and does nothing twice
// (docs/adr/010-engine-public-types.md). The caller chooses it: 1 to 128
// characters of ASCII letters, digits, and . _ : -, such as a UUID or
// "cli:<host>:<n>".
type OperationID string

// maxOperationID is the longest an OperationID may be.
const maxOperationID = 128

// Validate reports whether the ID has the form an engine accepts. An engine
// refuses a request whose OperationID does not, before it does anything.
func (id OperationID) Validate() error {
	if len(id) == 0 || len(id) > maxOperationID {
		return &Refusal{Code: RefusalInvalid, Reason: fmt.Sprintf("an operation ID is 1 to %d characters, not %d", maxOperationID, len(id))}
	}
	for index := range len(id) {
		switch character := id[index]; {
		case 'a' <= character && character <= 'z', 'A' <= character && character <= 'Z', '0' <= character && character <= '9':
		case character == '.', character == '_', character == ':', character == '-':
		default:
			return &Refusal{Code: RefusalInvalid, Reason: fmt.Sprintf("an operation ID holds only letters, digits, and . _ : -, not %q at %d", character, index)}
		}
	}
	return nil
}
