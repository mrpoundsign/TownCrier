package tts

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const maxONNXMetadataEntryBytes = 4 << 20

// ReadONNXMetadata reads top-level metadata_props entries from an ONNX ModelProto file
// without loading graph weights into memory.
func ReadONNXMetadata(modelPath string) (map[string]string, error) {
	if strings.TrimSpace(modelPath) == "" {
		return nil, errors.New("empty ONNX model path")
	}
	f, err := os.Open(modelPath) // #nosec G304 -- model path is managed by application configuration
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return readONNXMetadata(f)
}

func readONNXMetadata(r io.ReadSeeker) (map[string]string, error) {
	totalSize, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("seek ONNX end: %w", err)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek ONNX start: %w", err)
	}

	meta := make(map[string]string)
	for {
		tag, err := readVarint(r)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read ONNX field tag: %w", err)
		}

		fieldNum := tag >> 3
		wireType := tag & 0x7
		if fieldNum == 0 {
			return nil, errors.New("invalid ONNX protobuf field number 0")
		}

		switch wireType {
		case 0: // Varint
			if _, err := readVarint(r); err != nil {
				return nil, fmt.Errorf("read ONNX varint field %d: %w", fieldNum, err)
			}
		case 1: // 64-bit fixed
			if err := skipONNXBytes(r, 8, totalSize); err != nil {
				return nil, fmt.Errorf("skip ONNX 64-bit field %d: %w", fieldNum, err)
			}
		case 5: // 32-bit fixed
			if err := skipONNXBytes(r, 4, totalSize); err != nil {
				return nil, fmt.Errorf("skip ONNX 32-bit field %d: %w", fieldNum, err)
			}
		case 2: // Length-delimited
			length, err := readVarint(r)
			if err != nil {
				return nil, fmt.Errorf("read ONNX length for field %d: %w", fieldNum, err)
			}
			curPos, err := r.Seek(0, io.SeekCurrent)
			if err != nil {
				return nil, fmt.Errorf("query ONNX offset for field %d: %w", fieldNum, err)
			}
			if curPos < 0 || curPos > totalSize || length > uint64(totalSize-curPos) {
				return nil, fmt.Errorf("ONNX field %d length %d exceeds remaining bytes", fieldNum, length)
			}

			// Field 14 on onnx.ModelProto is repeated StringStringEntryProto metadata_props.
			if fieldNum == 14 && length <= maxONNXMetadataEntryBytes {
				buf := make([]byte, int(length))
				if _, err := io.ReadFull(r, buf); err != nil {
					return nil, fmt.Errorf("read ONNX metadata_props entry: %w", err)
				}
				k, v, err := parseONNXStringEntry(buf)
				if err != nil {
					return nil, fmt.Errorf("parse ONNX metadata_props entry: %w", err)
				}
				if k != "" {
					meta[k] = v
				}
				continue
			}

			if _, err := r.Seek(int64(length), io.SeekCurrent); err != nil {
				return nil, fmt.Errorf("skip ONNX field %d: %w", fieldNum, err)
			}
		default:
			return nil, fmt.Errorf("invalid ONNX protobuf wire type %d", wireType)
		}
	}

	return meta, nil
}

func skipONNXBytes(r io.ReadSeeker, n int64, totalSize int64) error {
	curPos, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if curPos < 0 || curPos > totalSize || n > totalSize-curPos {
		return io.ErrUnexpectedEOF
	}
	_, err = r.Seek(n, io.SeekCurrent)
	return err
}

func readVarint(r io.Reader) (uint64, error) {
	var (
		val   uint64
		shift uint
		buf   [1]byte
	)
	for i := range 10 {
		n, err := r.Read(buf[:])
		if err != nil {
			if errors.Is(err, io.EOF) && i == 0 && n == 0 {
				return 0, io.EOF
			}
			if errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if n == 0 {
			continue
		}
		b := buf[0]
		if i == 9 && b > 1 {
			return 0, errors.New("ONNX varint overflow")
		}
		val |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return val, nil
		}
		shift += 7
	}
	return 0, errors.New("ONNX varint overflow")
}

func parseONNXStringEntry(buf []byte) (string, string, error) {
	var key, value string
	for len(buf) > 0 {
		tag, n := binary.Uvarint(buf)
		if n <= 0 {
			return "", "", errors.New("invalid entry field tag")
		}
		buf = buf[n:]

		fieldNum := tag >> 3
		wireType := tag & 0x7
		if fieldNum == 0 {
			return "", "", errors.New("invalid entry field number 0")
		}

		switch wireType {
		case 0:
			_, vn := binary.Uvarint(buf)
			if vn <= 0 {
				return "", "", errors.New("invalid entry varint")
			}
			buf = buf[vn:]
		case 1:
			if len(buf) < 8 {
				return "", "", io.ErrUnexpectedEOF
			}
			buf = buf[8:]
		case 5:
			if len(buf) < 4 {
				return "", "", io.ErrUnexpectedEOF
			}
			buf = buf[4:]
		case 2:
			length, ln := binary.Uvarint(buf)
			if ln <= 0 {
				return "", "", errors.New("invalid entry length")
			}
			buf = buf[ln:]
			if length > uint64(len(buf)) {
				return "", "", io.ErrUnexpectedEOF
			}
			str := string(buf[:int(length)])
			buf = buf[int(length):]
			switch fieldNum {
			case 1:
				key = str
			case 2:
				value = str
			}
		default:
			return "", "", fmt.Errorf("invalid entry wire type %d", wireType)
		}
	}
	return key, value, nil
}

// ParseONNXSpeakerMap extracts a lowercase voice-name -> speaker-ID mapping from ONNX metadata_props.
// It checks "speaker2id", then "id2speaker", then "speaker_names".
func ParseONNXSpeakerMap(meta map[string]string) map[string]int {
	if len(meta) == 0 {
		return nil
	}

	if raw := strings.TrimSpace(meta["speaker2id"]); raw != "" {
		out := make(map[string]int)
		for entry := range strings.SplitSeq(raw, ",") {
			name, idStr, ok := strings.Cut(entry, "->")
			if !ok {
				continue
			}
			cleanName := strings.ToLower(strings.TrimSpace(name))
			id, err := strconv.Atoi(strings.TrimSpace(idStr))
			if cleanName != "" && err == nil && id >= 0 {
				out[cleanName] = id
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	if raw := strings.TrimSpace(meta["id2speaker"]); raw != "" {
		out := make(map[string]int)
		for entry := range strings.SplitSeq(raw, ",") {
			idStr, name, ok := strings.Cut(entry, "->")
			if !ok {
				continue
			}
			cleanName := strings.ToLower(strings.TrimSpace(name))
			id, err := strconv.Atoi(strings.TrimSpace(idStr))
			if cleanName != "" && err == nil && id >= 0 {
				out[cleanName] = id
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	if raw := strings.TrimSpace(meta["speaker_names"]); raw != "" {
		out := make(map[string]int)
		idx := 0
		for entry := range strings.SplitSeq(raw, ",") {
			cleanName := strings.ToLower(strings.TrimSpace(entry))
			if cleanName != "" {
				out[cleanName] = idx
				idx++
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	return nil
}

// ReadONNXSpeakerMap reads the embedded speaker-name -> speaker-ID map from an ONNX model file.
func ReadONNXSpeakerMap(modelPath string) (map[string]int, error) {
	meta, err := ReadONNXMetadata(modelPath)
	if err != nil {
		return nil, err
	}
	return ParseONNXSpeakerMap(meta), nil
}

// ResolveKokoroSpeakerID resolves a Kokoro voice ID or label using the loaded model's embedded
// speaker map first, falling back to ResolveSpeakerIDForModel when metadata is unavailable.
func ResolveKokoroSpeakerID(voiceID string, numSpeakers int, modelSpeakers map[string]int) int {
	v := VoiceIDFromLabel(voiceID)
	v = strings.TrimPrefix(v, "kokoro:")
	v = strings.TrimPrefix(v, "kokoro_intl:")

	inRange := func(id int) bool {
		return id >= 0 && (numSpeakers <= 0 || id < numSpeakers)
	}

	if len(modelSpeakers) > 0 {
		if id, ok := modelSpeakers[v]; ok && inRange(id) {
			return id
		}
		if v == "af" {
			for _, alias := range []string{"af_heart", "af_bella"} {
				if id, ok := modelSpeakers[alias]; ok && inRange(id) {
					return id
				}
			}
		}
		if v == "em_santa" {
			if id, ok := modelSpeakers["em_alex"]; ok && inRange(id) {
				return id
			}
		}
	}

	return ResolveSpeakerIDForModel(voiceID, numSpeakers)
}
