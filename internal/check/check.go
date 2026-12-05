// Package check is the result of one check on the Settings page: the TV, FileFin, the address
// for the TV, a live channel.
package check

// Result is how one check went.
type Result int

const (
	Pass Result = iota
	Fail
	Info // neither: a dry run, or a step left out after a failure
)

// Check is one line of a Verify or of the Settings page's status box.
type Check struct {
	Name   string
	Result Result
	Text   string
}
