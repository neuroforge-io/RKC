package brief

import (
	"fmt"
	"strings"
)

// Preserve first appearance even when an ID is used in many sections.
func citationOrder(refs []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

func partOffsets(sizes []int) []int {
	out := make([]int, len(sizes))
	total := 0
	for i, n := range sizes {
		total += n
		out[i] = total
	}
	return out
}

// pack never splits records. Prefix sums count UTF-8 bytes including all
// separators. A new page repeats the header and pays for every byte of it.
func pack(records []string, header, prefix string, limit, count int) ([]File, error) {
	sizes := make([]int, len(records))
	for i, record := range records {
		sizes[i] = len(record)
	}
	offsets := partOffsets(sizes)
	var out []File
	for start, prior := 0, 0; start < len(records); {
		end := start
		for end < len(records) && end-start < count && offsets[end]-prior <= limit-len(header) {
			end++
		}
		if end == start {
			return nil, fmt.Errorf("%s record %d exceeds the per-file byte limit", prefix, start+1)
		}
		data := []byte(header + strings.Join(records[start:end], ""))
		name := prefix + ".md"
		if start > 0 || end < len(records) {
			name = fmt.Sprintf("%s-%03d.md", prefix, len(out)+1)
		}
		out = append(out, File{Name: name, Data: data})
		start, prior = end, offsets[end-1]
	}
	return out, nil
}
