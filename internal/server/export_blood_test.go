package server

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tatoalo/degitide/internal/db"
)

func TestBloodExportHelperProducesPaginatedPDF(t *testing.T) {
	if _, ok := bloodExportHelperPath(); !ok {
		t.Skip("degitide-export helper is not installed; set DEGITIDE_EXPORT_HELPER or build //blood")
	}
	rows := make([]exportedTransaction, 0, 125)
	for i := 0; i < 125; i++ {
		rows = append(rows, exportedTransaction{
			AccountID: "savings", AccountName: "Savings, €",
			ID: fmt.Sprintf("trade-%03d", i), Date: "2026-11-11", Type: "SELL",
			ProductID: fmt.Sprintf("US%010d", i), Instrument: "Vanguard FTSE All-World UCITS ETF Distributing",
			Quantity: -1.25, UnitPrice: 123.456, Currency: "EUR", Fee: 0.5, Counterparty: "XETRA",
		})
	}
	started := time.Now()
	output, used, err := transactionsPDFBlood(db.Account{ID: "savings", Name: "Savings, €"}, rows, started)
	if err != nil || !used {
		t.Fatalf("blood export helper: used=%v err=%v", used, err)
	}
	if !bytes.HasPrefix(output, []byte("%PDF-1.7\n")) || !bytes.HasSuffix(output, []byte("%%EOF\n")) {
		t.Fatal("helper output is not a PDF")
	}
	if !bytes.Contains(output, []byte("/Filter /FlateDecode")) {
		t.Fatal("helper PDF does not compress page streams")
	}
	if pages := strings.Count(string(output), "/Type /Page\n"); pages < 2 {
		t.Fatalf("expected a paginated PDF, got %d page objects", pages)
	}
	if strings.Contains(string(output), "private-other-account") {
		t.Fatal("unexpected account data in export")
	}
}

func TestWinAnsiFallbackClassification(t *testing.T) {
	for _, text := range []string{"Café € (x) \\ y", "Épargne", "plain", "one\ttwo"} {
		if !winAnsiText(text) {
			t.Fatalf("expected WinAnsi encodable: %q", text)
		}
	}
	for _, text := range []string{"東京", "Привет", "emoji 😀"} {
		if winAnsiText(text) {
			t.Fatalf("expected fallback to Go font rendering: %q", text)
		}
	}
}
