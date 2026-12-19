package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sodinq/territory/internal/storage"
)

const FormatVersion = 1

type Document struct {
	FormatVersion int      `json:"formatVersion"`
	CreatedAt     string   `json:"createdAt,omitempty"`
	RecordCount   int      `json:"recordCount"`
	Records       []Record `json:"records"`
}

type Record struct {
	Key  string          `json:"key"`
	Data json.RawMessage `json:"data"`
}

func New(records []storage.Record, now time.Time) (*Document, error) {
	document := &Document{
		FormatVersion: FormatVersion,
		CreatedAt:     now.UTC().Format(time.RFC3339),
		Records:       make([]Record, 0, len(records)),
	}
	for _, record := range records {
		if !json.Valid(record.Data) {
			return nil, fmt.Errorf("backup: record %s is not a JSON document", record.Key)
		}
		document.Records = append(document.Records, Record{
			Key:  record.Key,
			Data: append(json.RawMessage(nil), record.Data...),
		})
	}
	document.RecordCount = len(document.Records)
	return document, nil
}

func Parse(data []byte) (*Document, error) {
	var document Document
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("backup: not a backup document: %w", err)
	}
	if err := document.Validate(); err != nil {
		return nil, err
	}
	return &document, nil
}

func (d *Document) Marshal() ([]byte, error) {
	payload, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("backup: encode: %w", err)
	}
	return append(payload, '\n'), nil
}

func (d *Document) Validate() error {
	if d.FormatVersion != FormatVersion {
		return fmt.Errorf("backup: format version %d is not supported by this build (want %d)", d.FormatVersion, FormatVersion)
	}
	if len(d.Records) == 0 {
		return errors.New("backup: the document holds no records")
	}
	if d.RecordCount != 0 && d.RecordCount != len(d.Records) {
		return fmt.Errorf("backup: recordCount says %d but the document holds %d records", d.RecordCount, len(d.Records))
	}
	seen := make(map[string]bool, len(d.Records))
	for _, record := range d.Records {
		if err := storage.ValidateRawKey(record.Key); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		if seen[record.Key] {
			return fmt.Errorf("backup: key %s appears twice", record.Key)
		}
		seen[record.Key] = true
		if len(record.Data) == 0 || !json.Valid(record.Data) {
			return fmt.Errorf("backup: record %s is not valid JSON", record.Key)
		}
	}
	return nil
}
