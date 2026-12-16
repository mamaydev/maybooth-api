package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// normalizeFrameImage memvalidasi dan menormalkan JPEG/PNG menjadi JPEG tanpa
// metadata dengan sisi terpanjang maksimal 1600 px kualitas 85.
func normalizeFrameImage(data []byte, contentType string) ([]byte, int, int, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, errInvalidFrame
	}
	switch contentType {
	case "image/jpeg":
		if format != "jpeg" {
			return nil, 0, 0, errInvalidFrame
		}
	case "image/png":
		if format != "png" {
			return nil, 0, 0, errInvalidFrame
		}
	default:
		return nil, 0, 0, errInvalidFrame
	}
	if config.Width < minFrameDimension || config.Width > maxFrameDimension ||
		config.Height < minFrameDimension || config.Height > maxFrameDimension {
		return nil, 0, 0, errInvalidFrame
	}
	decoded, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil || decodedFormat != format {
		return nil, 0, 0, errInvalidFrame
	}

	bounds := decoded.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	if width < minFrameDimension || width > maxFrameDimension ||
		height < minFrameDimension || height > maxFrameDimension {
		return nil, 0, 0, errInvalidFrame
	}

	opaque := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(opaque, opaque.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(opaque, opaque.Bounds(), decoded, bounds.Min, draw.Over)

	targetWidth, targetHeight := width, height
	longest := width
	if height > longest {
		longest = height
	}
	if longest > normalizedFrameMaxSide {
		scale := float64(normalizedFrameMaxSide) / float64(longest)
		targetWidth = int(math.Round(float64(width) * scale))
		targetHeight = int(math.Round(float64(height) * scale))
		if targetWidth < 1 {
			targetWidth = 1
		}
		if targetHeight < 1 {
			targetHeight = 1
		}
	}
	var output image.Image = opaque
	if targetWidth != width || targetHeight != height {
		output = resizeBilinear(opaque, targetWidth, targetHeight)
	}

	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, output, &jpeg.Options{Quality: normalizedJPEGQuality}); err != nil {
		return nil, 0, 0, errMediaUnavailable
	}
	return buffer.Bytes(), targetWidth, targetHeight, nil
}

func resizeBilinear(source *image.RGBA, width, height int) *image.RGBA {
	sourceWidth := source.Bounds().Dx()
	sourceHeight := source.Bounds().Dy()
	target := image.NewRGBA(image.Rect(0, 0, width, height))
	if width == 0 || height == 0 || sourceWidth == 0 || sourceHeight == 0 {
		return target
	}
	xRatio := float64(sourceWidth) / float64(width)
	yRatio := float64(sourceHeight) / float64(height)
	sourcePix := source.Pix
	targetPix := target.Pix
	for y := 0; y < height; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(math.Floor(sy))
		if y0 >= sourceHeight-1 {
			y0 = sourceHeight - 1
		}
		y1 := y0 + 1
		if y1 >= sourceHeight {
			y1 = y0
		}
		fy := sy - float64(y0)
		for x := 0; x < width; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(math.Floor(sx))
			if x0 >= sourceWidth-1 {
				x0 = sourceWidth - 1
			}
			x1 := x0 + 1
			if x1 >= sourceWidth {
				x1 = x0
			}
			fx := sx - float64(x0)
			offsets := [4]int{
				(y0*sourceWidth + x0) * 4,
				(y0*sourceWidth + x1) * 4,
				(y1*sourceWidth + x0) * 4,
				(y1*sourceWidth + x1) * 4,
			}
			weights := [4]float64{
				(1 - fx) * (1 - fy),
				fx * (1 - fy),
				(1 - fx) * fy,
				fx * fy,
			}
			dest := (y*width + x) * 4
			for channel := 0; channel < 3; channel++ {
				value := 0.0
				for index := 0; index < 4; index++ {
					value += float64(sourcePix[offsets[index]+channel]) * weights[index]
				}
				if value < 0 {
					value = 0
				}
				if value > 255 {
					value = 255
				}
				targetPix[dest+channel] = uint8(math.Round(value))
			}
			targetPix[dest+3] = 255
		}
	}
	return target
}

// mediaStore menyimpan byte frame di ROOM_MEDIA_DIR/rooms/<roomId>/<frameId>.jpg.
type mediaStore struct {
	dir string
}

func newMediaStore(dir string) *mediaStore {
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "maybooth-room-media")
	}
	return &mediaStore{dir: dir}
}

func safePathPart(value string) bool {
	if !isUUID(value) {
		return false
	}
	return !bytes.ContainsAny([]byte(value), `/\`)
}

func (m *mediaStore) roomsDir() string {
	return filepath.Join(m.dir, "rooms")
}

func (m *mediaStore) framePath(roomID, frameID string) (string, error) {
	if !safePathPart(roomID) || !safePathPart(frameID) {
		return "", errMediaUnavailable
	}
	return filepath.Join(m.roomsDir(), roomID, frameID+".jpg"), nil
}

func (m *mediaStore) writeFrame(roomID, frameID string, data []byte) error {
	path, err := m.framePath(roomID, frameID)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return errMediaUnavailable
	}
	temp, err := os.CreateTemp(dir, ".tmp-frame-*")
	if err != nil {
		return errMediaUnavailable
	}
	tempName := temp.Name()
	cleanup := func() {
		_ = temp.Close()
		_ = os.Remove(tempName)
	}
	if err := temp.Chmod(0o600); err != nil {
		cleanup()
		return errMediaUnavailable
	}
	if _, err := temp.Write(data); err != nil {
		cleanup()
		return errMediaUnavailable
	}
	if err := temp.Sync(); err != nil {
		cleanup()
		return errMediaUnavailable
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempName)
		return errMediaUnavailable
	}
	if err := os.Rename(tempName, path); err != nil {
		_ = os.Remove(tempName)
		return errMediaUnavailable
	}
	return nil
}

func (m *mediaStore) readFrame(roomID, frameID string) ([]byte, error) {
	path, err := m.framePath(roomID, frameID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errMediaUnavailable
	}
	return data, nil
}

func (m *mediaStore) deleteFrame(roomID, frameID string) error {
	path, err := m.framePath(roomID, frameID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ticketStore menyimpan hash tiket WebSocket sekali pakai di memori proses.
type wsTicket struct {
	roomID    string
	memberID  string
	expiresAt time.Time
}

type ticketStore struct {
	mu      sync.Mutex
	tickets map[string]wsTicket
	now     func() time.Time
}

func newTicketStore(now func() time.Time) *ticketStore {
	return &ticketStore{tickets: make(map[string]wsTicket), now: now}
}

func (s *ticketStore) issue(roomID, memberID string) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	expiresAt := s.now().Add(wsTicketTTL)
	key := hashTokenString(ticket)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tickets) > 1024 {
		now := s.now()
		for existing, value := range s.tickets {
			if !now.Before(value.expiresAt) {
				delete(s.tickets, existing)
			}
		}
	}
	s.tickets[key] = wsTicket{roomID: roomID, memberID: memberID, expiresAt: expiresAt}
	return ticket, expiresAt, nil
}

func (s *ticketStore) redeem(ticket, roomID string) (wsTicket, error) {
	if ticket == "" {
		return wsTicket{}, errInvalidCredential
	}
	key := hashTokenString(ticket)
	s.mu.Lock()
	value, ok := s.tickets[key]
	if ok {
		delete(s.tickets, key)
	}
	s.mu.Unlock()
	if !ok {
		return wsTicket{}, errInvalidCredential
	}
	if !s.now().Before(value.expiresAt) {
		return wsTicket{}, errInvalidCredential
	}
	if value.roomID != roomID {
		return wsTicket{}, errInvalidCredential
	}
	return value, nil
}

func (s *ticketStore) cleanupExpired() {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, value := range s.tickets {
		if !now.Before(value.expiresAt) {
			delete(s.tickets, key)
		}
	}
}

func (s *ticketStore) runCleanup(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.cleanupExpired()
		}
	}
}
