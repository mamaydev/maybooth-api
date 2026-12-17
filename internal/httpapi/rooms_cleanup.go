package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const orphanGracePeriod = time.Minute

// RunRoomCleanup menjalankan pembersihan retensi room saat startup lalu tiap
// interval sampai konteks selesai. Aman dipanggil bila store room tidak ada.
func (h *Handler) RunRoomCleanup(ctx context.Context) {
	if h == nil || h.api == nil || h.api.cfg.Rooms == nil {
		return
	}
	h.api.cleanupRoomsOnce(ctx)
	interval := h.api.cfg.RoomCleanupInterval
	if interval <= 0 {
		interval = defaultRoomCleanupInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.api.cleanupRoomsOnce(ctx)
		}
	}
}

func (a *api) cleanupRoomsOnce(ctx context.Context) {
	started := time.Now()
	now := a.cfg.Now()
	a.tickets.cleanupExpired()

	candidates, err := a.cfg.Rooms.ListCleanupCandidates(ctx, now)
	if err != nil {
		a.cfg.Logger.Warn("room_cleanup_failed", "stage", "list")
		return
	}

	roomsDeleted, framesDeleted := 0, 0
	for _, candidate := range candidates {
		room := candidate.Room
		if terminalStateError(room.State) == nil {
			updated, changed, reconcileErr := a.cfg.Rooms.ReconcileRoom(ctx, room.ID, now)
			if reconcileErr != nil {
				a.cfg.Logger.Warn("room_cleanup_failed", "stage", "reconcile")
				continue
			}
			if !changed || terminalStateError(updated.State) == nil {
				continue
			}
			a.broadcastStateChanged(updated, now)
			a.hub.closeRoom(updated.ID)
			room = updated
		}

		// Hapus berkas lebih dulu; bila gagal, baris dipertahankan agar
		// percobaan tick berikutnya mengulang penghapusan.
		mediaFailed := false
		for _, frameID := range candidate.FrameIDs {
			if removeErr := a.media.deleteFrame(room.ID, frameID); removeErr != nil {
				mediaFailed = true
				break
			}
		}
		if mediaFailed {
			a.cfg.Logger.Warn("room_cleanup_failed", "stage", "media")
			continue
		}
		_ = os.Remove(filepath.Join(a.media.roomsDir(), room.ID))
		if deleteErr := a.cfg.Rooms.DeleteRoom(ctx, room.ID); deleteErr != nil {
			a.cfg.Logger.Warn("room_cleanup_failed", "stage", "delete")
			continue
		}
		roomsDeleted++
		framesDeleted += len(candidate.FrameIDs)
	}

	orphansDeleted := a.cleanupOrphanMedia(ctx)
	a.cfg.Logger.Info("room_cleanup",
		"rooms_deleted", roomsDeleted,
		"frames_deleted", framesDeleted,
		"orphans_deleted", orphansDeleted,
		"duration_ms", time.Since(started).Milliseconds(),
	)
}

func (a *api) cleanupOrphanMedia(ctx context.Context) int {
	stored, err := a.cfg.Rooms.ListStoredFrames(ctx)
	if err != nil {
		a.cfg.Logger.Warn("room_cleanup_failed", "stage", "stored")
		return 0
	}
	roomsDir := a.media.roomsDir()
	entries, err := os.ReadDir(roomsDir)
	if err != nil {
		if !os.IsNotExist(err) {
			a.cfg.Logger.Warn("room_cleanup_failed", "stage", "walk")
		}
		return 0
	}
	realNow := time.Now()
	deleted := 0
	for _, entry := range entries {
		entryPath := filepath.Join(roomsDir, entry.Name())
		if !entry.IsDir() {
			info, infoErr := entry.Info()
			if infoErr == nil && realNow.Sub(info.ModTime()) >= orphanGracePeriod {
				if os.Remove(entryPath) == nil {
					deleted++
				}
			}
			continue
		}
		info, infoErr := entry.Info()
		roomOld := infoErr == nil && realNow.Sub(info.ModTime()) >= orphanGracePeriod
		files, readErr := os.ReadDir(entryPath)
		if readErr != nil {
			continue
		}
		roomID := entry.Name()
		roomStored := stored[roomID]
		for _, file := range files {
			if file.IsDir() {
				continue
			}
			fileInfo, statErr := file.Info()
			if statErr != nil || realNow.Sub(fileInfo.ModTime()) < orphanGracePeriod {
				continue
			}
			name := file.Name()
			keep := false
			if strings.HasSuffix(name, ".jpg") && safePathPart(roomID) {
				frameID := strings.TrimSuffix(name, ".jpg")
				if roomStored[frameID] {
					keep = true
				}
			}
			if keep {
				continue
			}
			if os.Remove(filepath.Join(entryPath, name)) == nil {
				deleted++
			}
		}
		if roomOld {
			_ = os.Remove(entryPath)
		}
	}
	return deleted
}
