package fakebin

// Record is the output of a real run of a harness, written by the live tests
// of agentkit: claudetest.Load, codextest.Load and opencodetest.Load read
// one.
type Record struct {
	Version string   // the release that ran
	Name    string   // the scenario: "exec-ok"
	Args    []string // the arguments it ran with, the machine taken out
	Stdout  []byte
	Exit    int
	Stderr  string // the tail
}

// Reply plays the record back.
func (r Record) Reply() Reply {
	reply := Reply{Stdout: r.Stdout, Exit: r.Exit}
	if r.Stderr != "" {
		reply.Stderr = []byte(r.Stderr + "\n")
	}

	return reply
}
