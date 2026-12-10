package pw

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"
)

// TopRow is one node line from `pw-top -b`.
type TopRow struct {
	State    string  `json:"state"` // R running, I idle, S suspended, C creating, E error
	ID       int     `json:"id"`
	Quantum  int     `json:"quantum"`
	Rate     int     `json:"rate"`
	Wait     string  `json:"wait"`
	Busy     string  `json:"busy"`
	WaitQ    float64 `json:"wait_quantum"`
	BusyQ    float64 `json:"busy_quantum"`
	Errors   int     `json:"errors"`
	Format   string  `json:"format,omitempty"`
	Name     string  `json:"name"`
	Follower bool    `json:"follower"`
}

// ParseTop parses `pw-top -b` output and returns the rows of the last complete
// sample. The first sample pw-top prints has no timing data yet, so earlier
// blocks are discarded.
func ParseTop(out []byte) []TopRow {
	var blocks [][]TopRow
	var cur []TopRow
	nameCol := -1
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "S" && f[1] == "ID" {
			if cur != nil {
				blocks = append(blocks, cur)
			}
			cur = []TopRow{}
			nameCol = strings.Index(line, "NAME")
			continue
		}
		if cur == nil || len(f) < 10 {
			continue
		}
		id, err := strconv.Atoi(f[1])
		if err != nil {
			continue
		}
		r := TopRow{State: f[0], ID: id, Wait: f[4], Busy: f[5]}
		r.Quantum, _ = strconv.Atoi(f[2])
		r.Rate, _ = strconv.Atoi(f[3])
		r.WaitQ, _ = strconv.ParseFloat(f[6], 64)
		r.BusyQ, _ = strconv.ParseFloat(f[7], 64)
		r.Errors, _ = strconv.Atoi(f[8])
		// Everything after ERR is "FORMAT NAME"; followers are marked " + ".
		tail := afterFields(line, 9)
		if i := strings.Index(tail, " + "); i >= 0 || strings.HasPrefix(tail, "+ ") {
			if i < 0 {
				i = -1
			}
			r.Follower = true
			r.Format = strings.TrimSpace(tail[:max(i, 0)])
			r.Name = strings.TrimSpace(tail[i+3:])
		} else if nameCol > 0 && len(line) > nameCol && line[nameCol-1] == ' ' {
			r.Name = strings.TrimSpace(line[nameCol:])
			r.Format = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(tail), r.Name))
		} else {
			r.Name = strings.TrimSpace(tail)
		}
		cur = append(cur, r)
	}
	if cur != nil {
		blocks = append(blocks, cur)
	}
	if len(blocks) == 0 {
		return nil
	}
	return blocks[len(blocks)-1]
}

// afterFields returns the remainder of line after skipping n whitespace
// separated fields.
func afterFields(line string, n int) string {
	i := 0
	for k := 0; k < n; k++ {
		for i < len(line) && line[i] == ' ' {
			i++
		}
		for i < len(line) && line[i] != ' ' {
			i++
		}
	}
	return line[i:]
}
