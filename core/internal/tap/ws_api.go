package tap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

type wsPage struct {
	Frames []WSFrame `json:"frames"`
	Next   int64     `json:"next_after_seq,omitempty"`
}

func (s *Store) wsFrames(ctx context.Context, id, after int64, limit int) (wsPage, error) {
	p := wsPage{Frames: []WSFrame{}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM flows WHERE seq=?", id).Scan(&exists); err != nil {
		return p, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT frame FROM ws_frames WHERE flow_id=? AND seq>? ORDER BY seq LIMIT ?", id, after, limit+1)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var frame WSFrame
		if err := rows.Scan(&raw); err != nil {
			return p, err
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			return p, err
		}
		p.Frames = append(p.Frames, frame)
	}
	if len(p.Frames) > limit {
		p.Frames = p.Frames[:limit]
		p.Next = p.Frames[limit-1].Seq
	}
	return p, rows.Err()
}

func (a *API) wsFrames(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "invalid flow ID", http.StatusBadRequest)
		return
	}
	after, err := queryInt(r, "after_seq", 0, 0, 1<<53-1)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	limit, err := queryInt(r, "limit", 100, 1, 250)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p, err := a.store.wsFrames(r.Context(), id, after, int(limit))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "storage unavailable", http.StatusInternalServerError)
		return
	}
	writeJSON(w, p)
}
