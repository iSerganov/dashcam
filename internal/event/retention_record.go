package event

import "time"

// RetentionRecord says that retention removed the oldest segments of the store, so its history
// now starts later. It is written with record_type "retention" into the hash chain before the
// segments go, so removing history is itself on the record.
type RetentionRecord struct {
	RecordType string    `json:"record_type"`
	Time       time.Time `json:"time"`
	// Chain names the chain the record is in and removed segments from: the level whose events it
	// holds, such as info, or empty for the main chain.
	Chain string `json:"chain,omitempty"`
	// Through is the newest segment removed; every segment written before it was removed too.
	Through  string `json:"through"`
	Segments int    `json:"segments"`
	Bytes    int64  `json:"bytes"`
	// HistoryFrom is when the newest removed segment ended: every record kept was written after.
	HistoryFrom time.Time `json:"history_from"`
	// Anchor is the hash the oldest record kept links to, where verifying the chain starts.
	Anchor string `json:"anchor"`
	// BySize is true when the size cap removed segments that were not yet past the retention
	// period, so the history kept is shorter than that period.
	BySize bool `json:"by_size,omitempty"`
	// PrevHash and Hash must stay the last fields: package chain hashes the line up to them.
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
}

// SetChain sets the retention record's place in the hash chain.
func (r *RetentionRecord) SetChain(prevHash, hash string) {
	r.PrevHash, r.Hash = prevHash, hash
}
