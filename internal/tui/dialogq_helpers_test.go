package tui

// Small accessors so the queue tests read the queue without depending on
// its representation.
func queueLen(m model) int { return len(m.modalQ) }

func queuedAction(m model, i int) string {
	if i >= len(m.modalQ) {
		return ""
	}
	return m.modalQ[i].action
}
