package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tatoalo/degitide/internal/db"
)

// The Blood helper renders the transaction-history PDF without the reflection,
// layout and font-subsetting overhead of the Go PDF library. It is optional:
// callers fall back to the pure-Go renderer when the binary is not installed.
type bloodExportRequest struct {
	AccountID   string           `json:"account_id"`
	AccountName string           `json:"account_name"`
	ExportedAt  string           `json:"exported_at"`
	Rows        []bloodExportRow `json:"rows"`
}

type bloodExportRow struct {
	Date         string `json:"date"`
	Instrument   string `json:"instrument"`
	Kind         string `json:"kind"`
	Quantity     string `json:"quantity"`
	UnitPrice    string `json:"unit_price"`
	Currency     string `json:"currency"`
	Fee          string `json:"fee"`
	ID           string `json:"id"`
	ProductID    string `json:"product_id"`
	Counterparty string `json:"counterparty"`
}

// winAnsiRune reports whether the built-in PDF fonts can encode r. Anything
// outside WinAnsi falls back to the Go renderer, which embeds the full font.
func winAnsiRune(r rune) bool {
	if r >= 0x20 && r <= 0x7e || r >= 0xa0 && r <= 0xff || r == '\t' || r == '\n' || r == '\r' {
		return true
	}
	switch r {
	case 0x20ac, 0x201a, 0x0192, 0x201e, 0x2026, 0x2020, 0x2021, 0x02c6, 0x2030,
		0x0160, 0x2039, 0x0152, 0x017d, 0x2018, 0x2019, 0x201c, 0x201d, 0x2022,
		0x2013, 0x2014, 0x02dc, 0x2122, 0x0161, 0x203a, 0x0153, 0x017e, 0x0178:
		return true
	}
	return false
}

func winAnsiText(s string) bool {
	for _, r := range s {
		if !winAnsiRune(r) {
			return false
		}
	}
	return true
}

func bloodExportHelperPath() (string, bool) {
	if path := strings.TrimSpace(os.Getenv("DEGITIDE_EXPORT_HELPER")); path != "" {
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return path, true
		}
		return "", false
	}
	if exe, err := os.Executable(); err == nil {
		for _, candidate := range []string{
			filepath.Join(filepath.Dir(exe), "degitide-export"),
			"/usr/local/libexec/degitide-export",
		} {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return candidate, true
			}
		}
	}
	if path, err := exec.LookPath("degitide-export"); err == nil {
		return path, true
	}
	return "", false
}

func transactionsPDFBlood(account db.Account, rows []exportedTransaction, now time.Time) ([]byte, bool, error) {
	helper, ok := bloodExportHelperPath()
	if !ok {
		return nil, false, nil
	}
	if !winAnsiText(account.Name) {
		return nil, false, nil
	}
	request := bloodExportRequest{
		AccountID:   account.ID,
		AccountName: account.Name,
		ExportedAt:  now.UTC().Format("02 Jan 2006, 15:04"),
		Rows:        make([]bloodExportRow, 0, len(rows)),
	}
	for _, row := range rows {
		if !winAnsiText(row.Instrument) || !winAnsiText(row.ID) || !winAnsiText(row.ProductID) || !winAnsiText(row.Counterparty) || !winAnsiText(row.Type) || !winAnsiText(row.Currency) {
			return nil, false, nil
		}
		request.Rows = append(request.Rows, bloodExportRow{
			Date:         row.Date,
			Instrument:   row.Instrument,
			Kind:         row.Type,
			Quantity:     exportNumber(row.Quantity),
			UnitPrice:    exportNumber(row.UnitPrice),
			Currency:     row.Currency,
			Fee:          exportNumber(row.Fee),
			ID:           row.ID,
			ProductID:    row.ProductID,
			Counterparty: row.Counterparty,
		})
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, true, fmt.Errorf("marshal blood export request: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, helper)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return nil, true, fmt.Errorf("blood export helper: %w: %s", err, message)
		}
		return nil, true, fmt.Errorf("blood export helper: %w", err)
	}
	out := stdout.Bytes()
	if len(out) < 16 || !bytes.HasPrefix(out, []byte("%PDF-")) || !bytes.Contains(out, []byte("%%EOF")) {
		return nil, true, errors.New("blood export helper returned an invalid PDF")
	}
	return out, true, nil
}
