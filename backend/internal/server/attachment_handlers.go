// Serves immutable prompt images and on-demand previews with a 30-day cache lifetime.

package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"slices"
	"strconv"
	"strings"

	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"

	"golang.org/x/image/draw"

	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
)

const (
	// attachmentCacheControl caches immutable image resources for 30 days.
	attachmentCacheControl = "private, max-age=2592000, immutable"

	// attachmentMaxPixels bounds a resized decode. A larger image is served
	// unchanged instead of allocating a full-frame decode per request.
	attachmentMaxPixels = 40 << 20
)

// promptImageVariant is one rendition of an immutable prompt image: the original
// or one downscaled to a supported dimension. Every route that serves prompt
// images answers through it, so they share sizes, caching, and security headers.
// These binary resources are outside the generated JSON SDK.
type promptImageVariant struct {
	identity     string // Names the image within its task.
	maxDimension int    // 0 selects the original.
}

// newPromptImageVariant reads the rendition that r asks for in its max parameter.
func newPromptImageVariant(r *http.Request, identity string) (*promptImageVariant, error) {
	v := &promptImageVariant{identity: identity}
	if value := r.URL.Query().Get("max"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || (n != apiconv.QueuedImageMaxDimension && n != apiconv.ConversationImageMaxDimension && n != apiconv.PaneImageMaxDimension) {
			return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "unsupported image max dimension"}
		}
		v.maxDimension = n
	}
	return v, nil
}

// writeNotModified answers a request whose client holds this rendition and
// reports whether it did, so callers can skip loading the image.
func (v *promptImageVariant) writeNotModified(w http.ResponseWriter, r *http.Request) bool {
	if !etagMatches(r.Header.Get("If-None-Match"), v.etag()) {
		return false
	}
	w.Header().Set("Cache-Control", attachmentCacheControl)
	w.Header().Set("ETag", v.etag())
	w.WriteHeader(http.StatusNotModified)
	return true
}

// write serves the rendition of the original image data.
func (v *promptImageVariant) write(w http.ResponseWriter, r *http.Request, mediaType string, data []byte) {
	// Persisted image metadata is a separate trust boundary from uploads.
	if !slices.Contains(v2.ImageUploadConstraints().AllowedMediaTypes, mediaType) {
		writeError(r.Context(), w, &api.Error{Status: http.StatusUnsupportedMediaType, Code: api.CodeBadRequest, Message: "unsupported image type"})
		return
	}
	if v.maxDimension > 0 {
		if scaled, ok := downscaleImage(data, mediaType, v.maxDimension); ok {
			data = scaled
		}
	}
	w.Header().Set("Cache-Control", attachmentCacheControl)
	w.Header().Set("ETag", v.etag())
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Disposition", `inline; filename="attachment-`+strings.ReplaceAll(v.identity, "/", "-")+imageExtension(mediaType)+`"`)
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (v *promptImageVariant) etag() string {
	return fmt.Sprintf(`"%s-%d"`, v.identity, v.maxDimension)
}

// attachmentError maps a lookup failure to its client-facing status.
func attachmentError(err error) error {
	if errors.Is(err, taskhistory.ErrAttachmentNotFound) {
		return &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "image not found"}
	}
	return err
}

// etagMatches reports whether an If-None-Match header value names etag.
func etagMatches(header, etag string) bool {
	for token := range strings.SplitSeq(header, ",") {
		if token = strings.TrimSpace(token); token == etag || token == "*" {
			return true
		}
	}
	return false
}

// imageExtension returns the filename extension for a served image type.
func imageExtension(mediaType string) string {
	switch mediaType {
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	default:
		return ".jpg"
	}
}

// downscaleImage fits a PNG or JPEG inside maxDimension on either axis. It
// reports false when the image must be served unchanged: an animated format,
// an orientation this decoder would lose, or a frame larger than the resize
// budget.
func downscaleImage(data []byte, mediaType string, maxDimension int) ([]byte, bool) {
	if mediaType != "image/png" && mediaType != "image/jpeg" {
		return nil, false
	}
	if mediaType == "image/jpeg" && jpegOrientation(data) != 1 {
		// The standard decoder ignores EXIF rotation, so a re-encode would show
		// a rotated thumbnail. The browser rotates the original correctly.
		return nil, false
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, false
	}
	if cfg.Width*cfg.Height > attachmentMaxPixels || max(cfg.Width, cfg.Height) <= maxDimension {
		return nil, false
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	edge := max(cfg.Width, cfg.Height)
	width := max(1, cfg.Width*maxDimension/edge)
	height := max(1, cfg.Height*maxDimension/edge)
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	if mediaType == "image/png" {
		if err := png.Encode(&buf, dst); err != nil {
			return nil, false
		}
	} else if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

// jpegOrientation returns the EXIF orientation tag of a JPEG image. It returns
// 1 when the image carries no Exif segment and 0 when the segment or the
// container is unreadable, so the caller can serve the original bytes.
func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 0
	}
	for i := 2; i+1 < len(data); {
		if data[i] != 0xff {
			return 0
		}
		marker := data[i+1]
		switch {
		case marker == 0xda || marker == 0xd9:
			// Start of scan or end of image: no Exif segment follows.
			return 1
		case marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7):
			i += 2
			continue
		}
		if i+4 > len(data) {
			return 0
		}
		length := int(data[i+2])<<8 | int(data[i+3])
		if length < 2 || i+2+length > len(data) {
			return 0
		}
		segment := data[i+4 : i+2+length]
		if marker == 0xe1 {
			if orientation, ok := exifOrientation(segment); ok {
				return orientation
			}
			return 1
		}
		i += 2 + length
	}
	// The scan ended without reaching the start of scan: undecodable container.
	return 0
}

// exifOrientation reads tag 0x0112 from an APP1 Exif payload.
func exifOrientation(segment []byte) (int, bool) {
	const exifHeader = "Exif\x00\x00"
	if !bytes.HasPrefix(segment, []byte(exifHeader)) {
		return 0, false
	}
	tiff := segment[len(exifHeader):]
	if len(tiff) < 8 {
		return 0, false
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0, false
	}
	if order.Uint16(tiff[2:4]) != 42 {
		return 0, false
	}
	dir := int(order.Uint32(tiff[4:8]))
	if dir < 8 || dir+2 > len(tiff) {
		return 0, false
	}
	count := int(order.Uint16(tiff[dir : dir+2]))
	for i := range count {
		entry := dir + 2 + i*12
		if entry+12 > len(tiff) {
			return 0, false
		}
		if order.Uint16(tiff[entry:entry+2]) != 0x0112 {
			continue
		}
		orientation := int(order.Uint16(tiff[entry+8 : entry+10]))
		if orientation >= 1 && orientation <= 8 {
			return orientation, true
		}
		return 0, false
	}
	return 1, true
}
