package plan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

func Save(path string, planned *Plan) (string, error) {
	encoded, err := Marshal(planned)
	if err != nil {
		return "", err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("open plan file: %w", err)
	}
	if err = restrictPlanFile(path, file); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("restrict plan file permissions: %w", err)
	}
	if _, err = file.Write(encoded); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("write plan file: %w", err)
	}
	if err = file.Close(); err != nil {
		return "", fmt.Errorf("close plan file: %w", err)
	}
	return fmt.Sprintf("plan file %q is unencrypted and may contain sensitive values", path), nil
}

func Load(path string) (*Plan, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read plan file: %w", err)
	}
	defer func() { _ = file.Close() }()
	var magic [2]byte
	n, readErr := io.ReadFull(file, magic[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("read plan file: %w", readErr)
	}
	afterPlanMagicRead()
	if n == len(magic) && magic[0] == 0x1f && magic[1] == 0x8b {
		compressedSize := int64(-1)
		if info, statErr := file.Stat(); statErr == nil {
			compressedSize = info.Size()
		}
		reader := io.MultiReader(bytes.NewReader(magic[:n]), file)
		archive, err := loadArchiveFromReader(reader, compressedSize, defaultArchiveLimits())
		if err != nil {
			return nil, fmt.Errorf("decode plan file: %w", err)
		}
		return archive.Plan, nil
	}
	encoded, err := io.ReadAll(io.MultiReader(bytes.NewReader(magic[:n]), file))
	if err != nil {
		return nil, fmt.Errorf("read plan file: %w", err)
	}
	encoded = bytes.TrimPrefix(bytes.TrimLeft(encoded, " \t\r\n"), utf8BOM)
	planned, err := Unmarshal(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode plan file: %w", err)
	}
	return planned, nil
}
