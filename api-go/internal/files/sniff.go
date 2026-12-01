package files

import "bytes"

// Sniff identifies a receipt file by its first bytes, never its name. It
// returns the extension to store it under and its content type, or ok=false
// for anything that isn't a JPEG, PNG, WebP, HEIC or PDF.
func Sniff(data []byte) (ext, contentType string, ok bool) {
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return ".jpg", "image/jpeg", true
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return ".png", "image/png", true
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return ".pdf", "application/pdf", true
	case len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return ".webp", "image/webp", true
	case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")):
		switch string(data[8:12]) {
		case "heic", "heix", "hevc", "heim", "heis", "mif1", "msf1":
			return ".heic", "image/heic", true
		}
	}
	return "", "", false
}
