package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const roomColumns = `
	id::text, state, capacity, invite_code, policy_version,
	design_id, paper_id, filter_id, background_id, countdown_seconds,
	created_at, expires_at, start_at, capture_at, capture_deadline,
	result_ready_at, media_delete_at, closed_at, close_reason, seq`

const memberColumns = `
	id::text, room_id::text, display_name, role, token_hash,
	consent_policy_version, consent_accepted_at, ready, joined_at`

const frameColumns = `
	id::text, room_id::text, member_id::text, content_type,
	width, height, size_bytes, uploaded_at`

type dbQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// RoomStore adalah operasi persisten room yang dipakai handler.
type RoomStore interface {
	CreateRoom(ctx context.Context, params CreateRoomParams) (RoomAggregate, MemberRecord, error)
	FindMemberByTokenHash(ctx context.Context, hash string) (MemberRecord, bool, error)
	JoinRoom(ctx context.Context, params JoinRoomParams) (RoomAggregate, MemberRecord, error)
	LoadRoom(ctx context.Context, roomID string) (RoomAggregate, error)
	ReconcileRoom(ctx context.Context, roomID string, now time.Time) (RoomRecord, bool, error)
	UpdateConsent(ctx context.Context, roomID, memberID, policyVersion string, now time.Time) (RoomRecord, MemberRecord, bool, error)
	UpdateSettings(ctx context.Context, roomID string, settings roomSettings, now time.Time) (RoomRecord, error)
	SetReady(ctx context.Context, roomID, memberID string, ready bool, now time.Time) (RoomRecord, MemberRecord, bool, error)
	StartRoom(ctx context.Context, roomID string, now time.Time, captureWindow time.Duration) (RoomRecord, bool, error)
	CloseRoom(ctx context.Context, roomID string, now time.Time) (RoomAggregate, error)
	GetFrame(ctx context.Context, roomID, frameID string) (FrameRecord, error)
	RecordFrameUpload(ctx context.Context, params FrameUploadParams) (FrameUploadResult, error)
	BumpSeq(ctx context.Context, roomID string) (int64, bool, error)
	ListCleanupCandidates(ctx context.Context, now time.Time) ([]CleanupCandidate, error)
	DeleteRoom(ctx context.Context, roomID string) error
	ListStoredFrames(ctx context.Context) (map[string]map[string]bool, error)
}

type CreateRoomParams struct {
	Capacity         int
	DisplayName      string
	PolicyVersion    string
	TokenHash        string
	BackgroundID     *string
	CountdownSeconds int
	Now              time.Time
	WaitingTTL       time.Duration
}

type JoinRoomParams struct {
	RoomID        string
	Code          string
	DisplayName   string
	PolicyVersion string
	TokenHash     string
	Now           time.Time
}

type FrameUploadParams struct {
	RoomID      string
	MemberID    string
	FrameID     string
	KeyHash     string
	BodyHash    string
	Width       int
	Height      int
	SizeBytes   int
	Now         time.Time
	MediaTTL    time.Duration
	WriteMedia  func(frameID string) error
	DeleteMedia func(frameID string) error
}

type FrameUploadResult struct {
	ResponseJSON []byte
	Replay       bool
	Frame        FrameRecord
	Room         RoomRecord
	Completed    bool
	OldFrameID   string
	FrameSeq     int64
	StateSeq     int64
	ResultSeq    int64
}

type CleanupCandidate struct {
	Room     RoomRecord
	FrameIDs []string
}

func scanRoom(row interface{ Scan(dest ...any) error }) (RoomRecord, error) {
	var room RoomRecord
	err := row.Scan(
		&room.ID, &room.State, &room.Capacity, &room.InviteCode, &room.PolicyVersion,
		&room.DesignID, &room.PaperID, &room.FilterID, &room.BackgroundID, &room.CountdownSeconds,
		&room.CreatedAt, &room.ExpiresAt, &room.StartAt, &room.CaptureAt, &room.CaptureDeadline,
		&room.ResultReadyAt, &room.MediaDeleteAt, &room.ClosedAt, &room.CloseReason, &room.Seq,
	)
	return room, err
}

func scanMember(row interface{ Scan(dest ...any) error }) (MemberRecord, error) {
	var member MemberRecord
	err := row.Scan(
		&member.ID, &member.RoomID, &member.DisplayName, &member.Role, &member.TokenHash,
		&member.ConsentPolicyVersion, &member.ConsentAcceptedAt, &member.Ready, &member.JoinedAt,
	)
	return member, err
}

func scanFrame(row interface{ Scan(dest ...any) error }) (FrameRecord, error) {
	var frame FrameRecord
	err := row.Scan(
		&frame.ID, &frame.RoomID, &frame.MemberID, &frame.ContentType,
		&frame.Width, &frame.Height, &frame.SizeBytes, &frame.UploadedAt,
	)
	return frame, err
}

func loadRoomWith(ctx context.Context, q dbQuerier, roomID string, forUpdate bool) (RoomRecord, error) {
	sql := `SELECT ` + roomColumns + ` FROM rooms WHERE id = $1::uuid`
	if forUpdate {
		sql += ` FOR UPDATE`
	}
	room, err := scanRoom(q.QueryRow(ctx, sql, roomID))
	if errors.Is(err, pgx.ErrNoRows) {
		return RoomRecord{}, errRoomNotFound
	}
	if err != nil {
		return RoomRecord{}, errRoomUnavailable
	}
	return room, nil
}

func loadMembersWith(ctx context.Context, q dbQuerier, roomID string) ([]MemberRecord, error) {
	rows, err := q.Query(ctx, `SELECT `+memberColumns+` FROM room_members WHERE room_id = $1::uuid ORDER BY joined_at ASC, id ASC`, roomID)
	if err != nil {
		return nil, errRoomUnavailable
	}
	defer rows.Close()
	members := make([]MemberRecord, 0)
	for rows.Next() {
		member, err := scanMember(rows)
		if err != nil {
			return nil, errRoomUnavailable
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, errRoomUnavailable
	}
	return members, nil
}

func loadFramesWith(ctx context.Context, q dbQuerier, roomID string) ([]FrameRecord, error) {
	rows, err := q.Query(ctx, `SELECT `+frameColumns+` FROM room_frames WHERE room_id = $1::uuid ORDER BY uploaded_at ASC, id ASC`, roomID)
	if err != nil {
		return nil, errRoomUnavailable
	}
	defer rows.Close()
	frames := make([]FrameRecord, 0)
	for rows.Next() {
		frame, err := scanFrame(rows)
		if err != nil {
			return nil, errRoomUnavailable
		}
		frames = append(frames, frame)
	}
	if err := rows.Err(); err != nil {
		return nil, errRoomUnavailable
	}
	return frames, nil
}

func loadAggregateWith(ctx context.Context, q dbQuerier, roomID string) (RoomAggregate, error) {
	room, err := loadRoomWith(ctx, q, roomID, false)
	if err != nil {
		return RoomAggregate{}, err
	}
	members, err := loadMembersWith(ctx, q, roomID)
	if err != nil {
		return RoomAggregate{}, err
	}
	frames, err := loadFramesWith(ctx, q, roomID)
	if err != nil {
		return RoomAggregate{}, err
	}
	return RoomAggregate{Room: room, Members: members, Frames: frames}, nil
}

func terminalStateError(state string) error {
	switch state {
	case roomStateClosed:
		return errRoomClosed
	case roomStateExpired:
		return errRoomExpired
	default:
		return nil
	}
}

func reconcileRoomTx(ctx context.Context, tx pgx.Tx, room RoomRecord, now time.Time) (RoomRecord, bool, error) {
	var nextState, reason string
	switch room.State {
	case roomStateWaiting:
		if now.Before(room.ExpiresAt) {
			return room, false, nil
		}
		nextState, reason = roomStateExpired, "waiting_expired"
	case roomStateCapturing:
		if room.CaptureDeadline == nil || now.Before(*room.CaptureDeadline) {
			return room, false, nil
		}
		nextState, reason = roomStateClosed, "capture_incomplete"
	case roomStateResultAvailable:
		if room.MediaDeleteAt == nil || now.Before(*room.MediaDeleteAt) {
			return room, false, nil
		}
		nextState, reason = roomStateExpired, "retention_elapsed"
	default:
		return room, false, nil
	}
	updated, err := scanRoom(tx.QueryRow(ctx, `
		UPDATE rooms
		SET state = $2, close_reason = $3, closed_at = $4, seq = seq + 1
		WHERE id = $1::uuid
		RETURNING `+roomColumns, room.ID, nextState, reason, now))
	if err != nil {
		return RoomRecord{}, false, errRoomUnavailable
	}
	return updated, true, nil
}

func (s *PostgresStore) CreateRoom(ctx context.Context, params CreateRoomParams) (RoomAggregate, MemberRecord, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Ambil item katalog terbit pertama sesuai kapasitas sebagai pengaturan default.
	settings, err := defaultRoomSettings(ctx, tx, params.Capacity, params.BackgroundID)
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, err
	}

	var room RoomRecord
	created := false
	for attempt := 0; attempt < 8; attempt++ {
		code, codeErr := newInviteCode()
		if codeErr != nil {
			return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
		}
		row := tx.QueryRow(ctx, `
			INSERT INTO rooms (
				state, capacity, invite_code, policy_version,
				design_id, paper_id, filter_id, background_id, countdown_seconds,
				created_at, expires_at, seq
			) VALUES ('waiting', $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1)
			RETURNING `+roomColumns,
			params.Capacity, code, params.PolicyVersion,
			settings.DesignID, settings.PaperID, settings.FilterID, settings.BackgroundID, settings.CountdownSeconds,
			params.Now, params.Now.Add(params.WaitingTTL))
		room, err = scanRoom(row)
		if err == nil {
			created = true
			break
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			continue
		}
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	if !created {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}

	member, err := scanMember(tx.QueryRow(ctx, `
		INSERT INTO room_members (
			room_id, display_name, role, token_hash,
			consent_policy_version, consent_accepted_at, ready, joined_at
		) VALUES ($1::uuid, $2, 'host', $3, $4, $5, false, $5)
		RETURNING `+memberColumns,
		room.ID, params.DisplayName, params.TokenHash, params.PolicyVersion, params.Now))
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	return RoomAggregate{
		Room:    room,
		Members: []MemberRecord{member},
		Frames:  []FrameRecord{},
	}, member, nil
}

func defaultRoomSettings(ctx context.Context, q dbQuerier, capacity int, backgroundID *string) (roomSettings, error) {
	rows, err := q.Query(ctx, `
		SELECT kind, slug, spec
		FROM catalog_items
		WHERE status = 'published'
		ORDER BY CASE kind
			WHEN 'strip_design' THEN 0
			WHEN 'paper' THEN 1
			WHEN 'filter' THEN 2
			WHEN 'background' THEN 3
			ELSE 4
		END, sort_order ASC, slug ASC`)
	if err != nil {
		return roomSettings{}, errRoomUnavailable
	}
	defer rows.Close()

	settings := roomSettings{BackgroundID: backgroundID, CountdownSeconds: 5}
	foundDesign, foundPaper, foundFilter := false, false, false
	for rows.Next() {
		var kind, slug string
		var spec []byte
		if err := rows.Scan(&kind, &slug, &spec); err != nil {
			return roomSettings{}, errRoomUnavailable
		}
		switch kind {
		case "strip_design":
			if !foundDesign && designSupportsCapacity(spec, capacity) {
				settings.DesignID = slug
				foundDesign = true
			}
		case "paper":
			if !foundPaper {
				settings.PaperID = slug
				foundPaper = true
			}
		case "filter":
			if !foundFilter {
				settings.FilterID = slug
				foundFilter = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return roomSettings{}, errRoomUnavailable
	}
	if !foundDesign || !foundPaper || !foundFilter {
		return roomSettings{}, errRoomUnavailable
	}
	if backgroundID != nil {
		// Pastikan latar default yang diminta memang item terbit.
		var exists bool
		if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_items WHERE kind = 'background' AND slug = $1 AND status = 'published')`, *backgroundID).Scan(&exists); err != nil {
			return roomSettings{}, errRoomUnavailable
		}
		if !exists {
			settings.BackgroundID = nil
		}
	}
	return settings, nil
}

func designSupportsCapacity(spec []byte, capacity int) bool {
	var parsed struct {
		Variants map[string]json.RawMessage `json:"variants"`
	}
	if err := json.Unmarshal(spec, &parsed); err != nil {
		return false
	}
	key := map[int]string{2: "2", 3: "3", 4: "4"}[capacity]
	raw, ok := parsed.Variants[key]
	if !ok {
		return false
	}
	var variant struct {
		Slots []json.RawMessage `json:"slots"`
	}
	if err := json.Unmarshal(raw, &variant); err != nil {
		return false
	}
	return len(variant.Slots) == capacity
}

func (s *PostgresStore) FindMemberByTokenHash(ctx context.Context, hash string) (MemberRecord, bool, error) {
	member, err := scanMember(s.pool.QueryRow(ctx, `SELECT `+memberColumns+` FROM room_members WHERE token_hash = $1`, hash))
	if errors.Is(err, pgx.ErrNoRows) {
		return MemberRecord{}, false, nil
	}
	if err != nil {
		return MemberRecord{}, false, errRoomUnavailable
	}
	return member, true, nil
}

func (s *PostgresStore) JoinRoom(ctx context.Context, params JoinRoomParams) (RoomAggregate, MemberRecord, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	room, err := loadRoomWith(ctx, tx, params.RoomID, true)
	if err != nil {
		if errors.Is(err, errRoomNotFound) && !isUUID(params.RoomID) {
			return RoomAggregate{}, MemberRecord{}, errRoomNotFound
		}
		return RoomAggregate{}, MemberRecord{}, err
	}
	if params.Code != room.InviteCode {
		return RoomAggregate{}, MemberRecord{}, errInvalidJoinCode
	}

	updatedRoom, transitioned, err := reconcileRoomTx(ctx, tx, room, params.Now)
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, err
	}
	if transitioned {
		if err := tx.Commit(ctx); err != nil {
			return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
		}
		if terminalErr := terminalStateError(updatedRoom.State); terminalErr != nil {
			return RoomAggregate{}, MemberRecord{}, terminalErr
		}
		return RoomAggregate{}, MemberRecord{}, errRoomAlreadyStarted
	}
	room = updatedRoom
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		return RoomAggregate{}, MemberRecord{}, terminalErr
	}
	if room.State != roomStateWaiting {
		return RoomAggregate{}, MemberRecord{}, errRoomAlreadyStarted
	}

	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM room_members WHERE room_id = $1::uuid`, room.ID).Scan(&count); err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	if count >= room.Capacity {
		return RoomAggregate{}, MemberRecord{}, errRoomFull
	}

	member, err := scanMember(tx.QueryRow(ctx, `
		INSERT INTO room_members (
			room_id, display_name, role, token_hash,
			consent_policy_version, consent_accepted_at, ready, joined_at
		) VALUES ($1::uuid, $2, 'participant', $3, $4, $5, false, $5)
		RETURNING `+memberColumns,
		room.ID, params.DisplayName, params.TokenHash, params.PolicyVersion, params.Now))
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	room, err = scanRoom(tx.QueryRow(ctx, `UPDATE rooms SET seq = seq + 1 WHERE id = $1::uuid RETURNING `+roomColumns, room.ID))
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	members, err := loadMembersWith(ctx, tx, room.ID)
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, err
	}
	frames, err := loadFramesWith(ctx, tx, room.ID)
	if err != nil {
		return RoomAggregate{}, MemberRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomAggregate{}, MemberRecord{}, errRoomUnavailable
	}
	return RoomAggregate{Room: room, Members: members, Frames: frames}, member, nil
}

func (s *PostgresStore) LoadRoom(ctx context.Context, roomID string) (RoomAggregate, error) {
	if !isUUID(roomID) {
		return RoomAggregate{}, errRoomNotFound
	}
	return loadAggregateWith(ctx, s.pool, roomID)
}

func (s *PostgresStore) ReconcileRoom(ctx context.Context, roomID string, now time.Time) (RoomRecord, bool, error) {
	if !isUUID(roomID) {
		return RoomRecord{}, false, errRoomNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomRecord{}, false, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := loadRoomWith(ctx, tx, roomID, true)
	if err != nil {
		return RoomRecord{}, false, err
	}
	updated, transitioned, err := reconcileRoomTx(ctx, tx, room, now)
	if err != nil {
		return RoomRecord{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomRecord{}, false, errRoomUnavailable
	}
	return updated, transitioned, nil
}

func (s *PostgresStore) UpdateConsent(ctx context.Context, roomID, memberID, policyVersion string, now time.Time) (RoomRecord, MemberRecord, bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := loadRoomWith(ctx, tx, roomID, true)
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, err
	}
	member, err := scanMember(tx.QueryRow(ctx, `SELECT `+memberColumns+` FROM room_members WHERE id = $1::uuid AND room_id = $2::uuid FOR UPDATE`, memberID, roomID))
	if errors.Is(err, pgx.ErrNoRows) {
		return RoomRecord{}, MemberRecord{}, false, errInvalidCredential
	}
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	if member.ConsentPolicyVersion == policyVersion {
		if err := tx.Commit(ctx); err != nil {
			return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
		}
		return room, member, false, nil
	}
	member, err = scanMember(tx.QueryRow(ctx, `
		UPDATE room_members
		SET consent_policy_version = $2, consent_accepted_at = $3
		WHERE id = $1::uuid
		RETURNING `+memberColumns, memberID, policyVersion, now))
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	room, err = scanRoom(tx.QueryRow(ctx, `UPDATE rooms SET seq = seq + 1 WHERE id = $1::uuid RETURNING `+roomColumns, roomID))
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	return room, member, true, nil
}

func (s *PostgresStore) UpdateSettings(ctx context.Context, roomID string, settings roomSettings, now time.Time) (RoomRecord, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomRecord{}, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := loadRoomWith(ctx, tx, roomID, true)
	if err != nil {
		return RoomRecord{}, err
	}
	updated, transitioned, err := reconcileRoomTx(ctx, tx, room, now)
	if err != nil {
		return RoomRecord{}, err
	}
	if transitioned {
		if err := tx.Commit(ctx); err != nil {
			return RoomRecord{}, errRoomUnavailable
		}
		if terminalErr := terminalStateError(updated.State); terminalErr != nil {
			return RoomRecord{}, terminalErr
		}
		return RoomRecord{}, errInvalidState
	}
	room = updated
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		return RoomRecord{}, terminalErr
	}
	if room.State != roomStateWaiting {
		return RoomRecord{}, errInvalidState
	}
	room, err = scanRoom(tx.QueryRow(ctx, `
		UPDATE rooms
		SET design_id = $2, paper_id = $3, filter_id = $4, background_id = $5,
		    countdown_seconds = $6, seq = seq + 1
		WHERE id = $1::uuid
		RETURNING `+roomColumns,
		roomID, settings.DesignID, settings.PaperID, settings.FilterID,
		settings.BackgroundID, settings.CountdownSeconds))
	if err != nil {
		return RoomRecord{}, errRoomUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomRecord{}, errRoomUnavailable
	}
	return room, nil
}

func (s *PostgresStore) SetReady(ctx context.Context, roomID, memberID string, ready bool, now time.Time) (RoomRecord, MemberRecord, bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := loadRoomWith(ctx, tx, roomID, true)
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, err
	}
	updated, transitioned, err := reconcileRoomTx(ctx, tx, room, now)
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, err
	}
	if transitioned {
		if err := tx.Commit(ctx); err != nil {
			return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
		}
		if terminalErr := terminalStateError(updated.State); terminalErr != nil {
			return RoomRecord{}, MemberRecord{}, false, terminalErr
		}
		return RoomRecord{}, MemberRecord{}, false, errInvalidState
	}
	room = updated
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		return RoomRecord{}, MemberRecord{}, false, terminalErr
	}
	if room.State != roomStateWaiting {
		return RoomRecord{}, MemberRecord{}, false, errInvalidState
	}
	member, err := scanMember(tx.QueryRow(ctx, `SELECT `+memberColumns+` FROM room_members WHERE id = $1::uuid AND room_id = $2::uuid FOR UPDATE`, memberID, roomID))
	if errors.Is(err, pgx.ErrNoRows) {
		return RoomRecord{}, MemberRecord{}, false, errInvalidCredential
	}
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	if member.Ready == ready {
		if err := tx.Commit(ctx); err != nil {
			return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
		}
		return room, member, false, nil
	}
	member, err = scanMember(tx.QueryRow(ctx, `UPDATE room_members SET ready = $2 WHERE id = $1::uuid RETURNING `+memberColumns, memberID, ready))
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	room, err = scanRoom(tx.QueryRow(ctx, `UPDATE rooms SET seq = seq + 1 WHERE id = $1::uuid RETURNING `+roomColumns, roomID))
	if err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomRecord{}, MemberRecord{}, false, errRoomUnavailable
	}
	return room, member, true, nil
}

func (s *PostgresStore) StartRoom(ctx context.Context, roomID string, now time.Time, captureWindow time.Duration) (RoomRecord, bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomRecord{}, false, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := loadRoomWith(ctx, tx, roomID, true)
	if err != nil {
		return RoomRecord{}, false, err
	}
	updated, transitioned, err := reconcileRoomTx(ctx, tx, room, now)
	if err != nil {
		return RoomRecord{}, false, err
	}
	if transitioned {
		if err := tx.Commit(ctx); err != nil {
			return RoomRecord{}, false, errRoomUnavailable
		}
		if terminalErr := terminalStateError(updated.State); terminalErr != nil {
			return RoomRecord{}, false, terminalErr
		}
		return RoomRecord{}, false, errInvalidState
	}
	room = updated
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		return RoomRecord{}, false, terminalErr
	}
	if room.State == roomStateCapturing || room.State == roomStateResultAvailable {
		if err := tx.Commit(ctx); err != nil {
			return RoomRecord{}, false, errRoomUnavailable
		}
		return room, false, nil
	}
	if room.State != roomStateWaiting {
		return RoomRecord{}, false, errInvalidState
	}
	var total, notReady int
	if err := tx.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE NOT ready)
		FROM room_members WHERE room_id = $1::uuid`, roomID).Scan(&total, &notReady); err != nil {
		return RoomRecord{}, false, errRoomUnavailable
	}
	if total < 2 {
		return RoomRecord{}, false, errNotEnoughParticipants
	}
	if notReady > 0 {
		return RoomRecord{}, false, errNotAllReady
	}
	startAt := now
	captureAt := now.Add(time.Duration(room.CountdownSeconds) * time.Second)
	captureDeadline := captureAt.Add(captureWindow)
	room, err = scanRoom(tx.QueryRow(ctx, `
		UPDATE rooms
		SET state = 'capturing', start_at = $2, capture_at = $3, capture_deadline = $4, seq = seq + 1
		WHERE id = $1::uuid
		RETURNING `+roomColumns, roomID, startAt, captureAt, captureDeadline))
	if err != nil {
		return RoomRecord{}, false, errRoomUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomRecord{}, false, errRoomUnavailable
	}
	return room, true, nil
}

func (s *PostgresStore) CloseRoom(ctx context.Context, roomID string, now time.Time) (RoomAggregate, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RoomAggregate{}, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := loadRoomWith(ctx, tx, roomID, true)
	if err != nil {
		return RoomAggregate{}, err
	}
	updated, transitioned, err := reconcileRoomTx(ctx, tx, room, now)
	if err != nil {
		return RoomAggregate{}, err
	}
	if transitioned {
		if err := tx.Commit(ctx); err != nil {
			return RoomAggregate{}, errRoomUnavailable
		}
		if terminalErr := terminalStateError(updated.State); terminalErr != nil {
			return RoomAggregate{}, terminalErr
		}
		return RoomAggregate{}, errRoomClosed
	}
	room = updated
	if room.State == roomStateClosed {
		aggregate, err := loadAggregateWith(ctx, tx, room.ID)
		if err != nil {
			return RoomAggregate{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return RoomAggregate{}, errRoomUnavailable
		}
		return aggregate, nil
	}
	if room.State == roomStateExpired {
		return RoomAggregate{}, errRoomExpired
	}
	room, err = scanRoom(tx.QueryRow(ctx, `
		UPDATE rooms
		SET state = 'closed', close_reason = 'host_closed', closed_at = $2,
		    media_delete_at = $2, seq = seq + 1
		WHERE id = $1::uuid
		RETURNING `+roomColumns, roomID, now))
	if err != nil {
		return RoomAggregate{}, errRoomUnavailable
	}
	members, err := loadMembersWith(ctx, tx, room.ID)
	if err != nil {
		return RoomAggregate{}, err
	}
	frames, err := loadFramesWith(ctx, tx, room.ID)
	if err != nil {
		return RoomAggregate{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomAggregate{}, errRoomUnavailable
	}
	return RoomAggregate{Room: room, Members: members, Frames: frames}, nil
}

func (s *PostgresStore) GetFrame(ctx context.Context, roomID, frameID string) (FrameRecord, error) {
	if !isUUID(roomID) || !isUUID(frameID) {
		return FrameRecord{}, errFrameNotFound
	}
	frame, err := scanFrame(s.pool.QueryRow(ctx, `SELECT `+frameColumns+` FROM room_frames WHERE id = $1::uuid AND room_id = $2::uuid`, frameID, roomID))
	if errors.Is(err, pgx.ErrNoRows) {
		return FrameRecord{}, errFrameNotFound
	}
	if err != nil {
		return FrameRecord{}, errRoomUnavailable
	}
	return frame, nil
}

func (s *PostgresStore) RecordFrameUpload(ctx context.Context, params FrameUploadParams) (FrameUploadResult, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return FrameUploadResult{}, errRoomUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	room, err := loadRoomWith(ctx, tx, params.RoomID, true)
	if err != nil {
		return FrameUploadResult{}, err
	}

	// Replay idempotensi diperiksa sebelum state/tenggat agar retry unggahan
	// terakhir tetap 200 setelah room menjadi result_available.
	var storedBodyHash, storedResponse string
	err = tx.QueryRow(ctx, `
		SELECT body_hash, response FROM room_frame_idempotency
		WHERE room_id = $1::uuid AND member_id = $2::uuid AND key_hash = $3`,
		params.RoomID, params.MemberID, params.KeyHash).Scan(&storedBodyHash, &storedResponse)
	if err == nil {
		if storedBodyHash != params.BodyHash {
			return FrameUploadResult{}, errIdempotencyConflict
		}
		return FrameUploadResult{ResponseJSON: []byte(storedResponse), Replay: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return FrameUploadResult{}, errRoomUnavailable
	}

	if room.State == roomStateClosed && room.CloseReason != nil && *room.CloseReason == "capture_incomplete" {
		return FrameUploadResult{}, errCaptureClosed
	}
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		return FrameUploadResult{}, terminalErr
	}
	if room.State != roomStateCapturing {
		return FrameUploadResult{}, errInvalidState
	}
	if room.CaptureDeadline == nil || !params.Now.Before(*room.CaptureDeadline) {
		return FrameUploadResult{}, errCaptureClosed
	}

	// Pastikan anggota masih bagian dari room.
	var memberExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM room_members WHERE id = $1::uuid AND room_id = $2::uuid)`, params.MemberID, params.RoomID).Scan(&memberExists); err != nil {
		return FrameUploadResult{}, errRoomUnavailable
	}
	if !memberExists {
		return FrameUploadResult{}, errInvalidCredential
	}

	oldFrameID := ""
	err = tx.QueryRow(ctx, `SELECT id::text FROM room_frames WHERE room_id = $1::uuid AND member_id = $2::uuid FOR UPDATE`, params.RoomID, params.MemberID).Scan(&oldFrameID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return FrameUploadResult{}, errRoomUnavailable
	}

	if params.WriteMedia != nil {
		if err := params.WriteMedia(params.FrameID); err != nil {
			return FrameUploadResult{}, errMediaUnavailable
		}
	}
	mediaWritten := true
	cleanupNewMedia := func() {
		if mediaWritten && params.DeleteMedia != nil {
			_ = params.DeleteMedia(params.FrameID)
		}
	}

	if oldFrameID != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM room_frames WHERE id = $1::uuid`, oldFrameID); err != nil {
			cleanupNewMedia()
			return FrameUploadResult{}, errRoomUnavailable
		}
	}

	frame, err := scanFrame(tx.QueryRow(ctx, `
		INSERT INTO room_frames (id, room_id, member_id, content_type, width, height, size_bytes, uploaded_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'image/jpeg', $4, $5, $6, $7)
		RETURNING `+frameColumns,
		params.FrameID, params.RoomID, params.MemberID, params.Width, params.Height, params.SizeBytes, params.Now))
	if err != nil {
		cleanupNewMedia()
		return FrameUploadResult{}, errRoomUnavailable
	}

	var frameCount, memberCount int
	if err := tx.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM room_frames WHERE room_id = $1::uuid),
			(SELECT count(*) FROM room_members WHERE room_id = $1::uuid)`, params.RoomID).Scan(&frameCount, &memberCount); err != nil {
		cleanupNewMedia()
		return FrameUploadResult{}, errRoomUnavailable
	}
	// Room boleh dimulai dengan anggota lebih sedikit dari kapasitas. Sesi
	// selesai setelah semua anggota terdaftar mengunggah frame; slot sisanya
	// menjadi placeholder pada varian kapasitas di klien.
	completed := memberCount > 0 && frameCount >= memberCount

	var updatedRoom RoomRecord
	var finalSeq int64
	if completed {
		resultReadyAt := params.Now
		mediaDeleteAt := params.Now.Add(params.MediaTTL)
		updatedRoom, err = scanRoom(tx.QueryRow(ctx, `
			UPDATE rooms
			SET state = 'result_available', result_ready_at = $2, media_delete_at = $3, seq = seq + 3
			WHERE id = $1::uuid
			RETURNING `+roomColumns, params.RoomID, resultReadyAt, mediaDeleteAt))
		if err != nil {
			cleanupNewMedia()
			return FrameUploadResult{}, errRoomUnavailable
		}
		finalSeq = updatedRoom.Seq
	} else {
		updatedRoom, err = scanRoom(tx.QueryRow(ctx, `
			UPDATE rooms SET seq = seq + 1 WHERE id = $1::uuid RETURNING `+roomColumns, params.RoomID))
		if err != nil {
			cleanupNewMedia()
			return FrameUploadResult{}, errRoomUnavailable
		}
		finalSeq = updatedRoom.Seq
	}

	response := frameResponseFor(frame, updatedRoom, finalSeq, params.Now)
	responseJSON, err := json.Marshal(response)
	if err != nil {
		cleanupNewMedia()
		return FrameUploadResult{}, errRoomUnavailable
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO room_frame_idempotency (room_id, member_id, key_hash, body_hash, response, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6)`,
		params.RoomID, params.MemberID, params.KeyHash, params.BodyHash, string(responseJSON), params.Now); err != nil {
		cleanupNewMedia()
		return FrameUploadResult{}, errRoomUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		cleanupNewMedia()
		return FrameUploadResult{}, errRoomUnavailable
	}
	mediaWritten = false

	result := FrameUploadResult{
		ResponseJSON: responseJSON,
		Frame:        frame,
		Room:         updatedRoom,
		Completed:    completed,
		OldFrameID:   oldFrameID,
		FrameSeq:     finalSeq,
	}
	if completed {
		result.FrameSeq = finalSeq - 2
		result.StateSeq = finalSeq - 1
		result.ResultSeq = finalSeq
	}
	return result, nil
}

func (s *PostgresStore) BumpSeq(ctx context.Context, roomID string) (int64, bool, error) {
	var seq int64
	err := s.pool.QueryRow(ctx, `
		UPDATE rooms SET seq = seq + 1
		WHERE id = $1::uuid AND state IN ('waiting', 'capturing', 'result_available')
		RETURNING seq`, roomID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, errRoomUnavailable
	}
	return seq, true, nil
}

func (s *PostgresStore) ListCleanupCandidates(ctx context.Context, now time.Time) ([]CleanupCandidate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+roomColumns+`
		FROM rooms
		WHERE state IN ('closed', 'expired')
		   OR (state = 'waiting' AND expires_at <= $1)
		   OR (state = 'capturing' AND capture_deadline IS NOT NULL AND capture_deadline <= $1)
		   OR (state = 'result_available' AND media_delete_at IS NOT NULL AND media_delete_at <= $1)
		ORDER BY created_at ASC, id ASC`, now)
	if err != nil {
		return nil, errRoomUnavailable
	}
	rooms := make([]RoomRecord, 0)
	for rows.Next() {
		room, err := scanRoom(rows)
		if err != nil {
			rows.Close()
			return nil, errRoomUnavailable
		}
		rooms = append(rooms, room)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, errRoomUnavailable
	}
	rows.Close()

	candidates := make([]CleanupCandidate, 0, len(rooms))
	for _, room := range rooms {
		frameRows, err := s.pool.Query(ctx, `SELECT id::text FROM room_frames WHERE room_id = $1::uuid`, room.ID)
		if err != nil {
			return nil, errRoomUnavailable
		}
		frameIDs := make([]string, 0)
		for frameRows.Next() {
			var id string
			if err := frameRows.Scan(&id); err != nil {
				frameRows.Close()
				return nil, errRoomUnavailable
			}
			frameIDs = append(frameIDs, id)
		}
		if err := frameRows.Err(); err != nil {
			frameRows.Close()
			return nil, errRoomUnavailable
		}
		frameRows.Close()
		candidates = append(candidates, CleanupCandidate{Room: room, FrameIDs: frameIDs})
	}
	return candidates, nil
}

func (s *PostgresStore) DeleteRoom(ctx context.Context, roomID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM rooms WHERE id = $1::uuid`, roomID); err != nil {
		return errRoomUnavailable
	}
	return nil
}

func (s *PostgresStore) ListStoredFrames(ctx context.Context) (map[string]map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT room_id::text, id::text FROM room_frames`)
	if err != nil {
		return nil, errRoomUnavailable
	}
	defer rows.Close()
	result := make(map[string]map[string]bool)
	for rows.Next() {
		var roomID, frameID string
		if err := rows.Scan(&roomID, &frameID); err != nil {
			return nil, errRoomUnavailable
		}
		if result[roomID] == nil {
			result[roomID] = make(map[string]bool)
		}
		result[roomID][frameID] = true
	}
	if err := rows.Err(); err != nil {
		return nil, errRoomUnavailable
	}
	return result, nil
}
