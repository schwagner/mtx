package messages

import "github.com/schwagner/mtx/internal/core"

// mtx: delivery status on own messages in bridged rooms. Kept out of
// model.go so merges from upstream slk stay clean.

// SetDelivery records a delivery status for the message with ts, under
// core.Delivery.Update's rules. It reports whether anything changed.
func (m *Model) SetDelivery(ts string, d core.Delivery) bool {
	for i, msg := range m.messages {
		if msg.TS == ts {
			next := msg.Delivery.Update(d)
			if next == msg.Delivery {
				return false
			}
			m.messages[i].Delivery = next
			m.dropCache("SetDelivery")
			m.dirty()
			return true
		}
	}
	return false
}

// MarkReadThrough marks every message at or before ts read, where its
// status allows (core.Delivery.Read). It reports whether anything
// changed.
func (m *Model) MarkReadThrough(ts string) bool {
	changed := false
	for i, msg := range m.messages {
		if msg.TS > ts {
			continue
		}
		if next := msg.Delivery.Read(); next != msg.Delivery {
			m.messages[i].Delivery = next
			changed = true
		}
	}
	if changed {
		m.dropCache("MarkReadThrough")
		m.dirty()
	}
	return changed
}
