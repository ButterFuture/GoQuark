package tui

// Dialog queue.
//
// Two kinds of dialog reach the screen:
//
//   - User flow: opened while handling the user's own key press or click,
//     or as the next step of a dialog the user just answered (a confirm
//     button that leads to a progress dialog, a follow-up question, an error
//     from the action just confirmed, the next file conflict). The user is
//     looking at that flow, so these open at once through showModal /
//     showConfirm / showProgress, replacing the dialog that led to them.
//
//   - Asynchronous: produced when a background command reports back —
//     download and list errors, profile load errors, a login failure, update
//     check results, the startup update prompt, the resume-downloads
//     question. They go through showAsync. When no dialog is up they open
//     at once (over the page, or in place of an open menu); when one is up
//     they wait in modalQ, in arrival order, and Update opens the next one
//     as soon as the screen is back on a page. A dialog equal to the one on
//     screen or to one already waiting is dropped.
//
// Exceptions:
//
//   - A progress dialog's own outcome (the update finished, failed, was
//     cancelled) replaces it directly: it is the end of that dialog, not a
//     newcomer, and must not wait behind anything queued meanwhile.
//   - An expired session moves to the login screen and drops the queue:
//     what was on screen or waiting belongs to the session that ended.
//   - Quitting (q, Ctrl+C) and logging out drop the queue.

// pendingDialog is a dialog waiting for the screen. action is set for a
// confirm dialog and names what its primary button does.
type pendingDialog struct {
	title, body, kind, action string
}

func (d pendingDialog) same(o pendingDialog) bool { return d == o }

// current is the dialog on screen, comparable with queued ones.
func (m model) currentDialog() pendingDialog {
	return pendingDialog{title: m.modalTitle, body: m.modalBody, kind: m.modalKind, action: m.confirmAction}
}

// showAsync opens d now if no dialog is up, else queues it behind the
// others. See the comment at the top of this file.
func (m model) showAsync(d pendingDialog) model {
	if m.quitting {
		return m
	}
	if m.mode == modeModal {
		if d.same(m.currentDialog()) {
			return m
		}
		for _, q := range m.modalQ {
			if d.same(q) {
				return m
			}
		}
		m.modalQ = append(m.modalQ, d)
		return m
	}
	return m.openDialog(d)
}

func (m model) openDialog(d pendingDialog) model {
	if d.action != "" {
		return m.showConfirm(d.title, d.body, d.action)
	}
	return m.showModal(d.title, d.body, d.kind, m.page())
}

// nextQueued opens the next waiting dialog once the screen is back on a
// page. Update calls it after every message.
func (m model) nextQueued() model {
	if len(m.modalQ) == 0 || m.quitting || m.mode == modeModal || m.mode == modeMenu {
		return m
	}
	d := m.modalQ[0]
	m.modalQ = m.modalQ[1:]
	if len(m.modalQ) == 0 {
		m.modalQ = nil
	}
	return m.openDialog(d)
}

// dropQueued forgets every waiting dialog.
func (m model) dropQueued() model {
	m.modalQ = nil
	return m
}
