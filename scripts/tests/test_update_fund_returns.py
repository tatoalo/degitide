import http.client
import importlib.util
import io
import unittest
import urllib.error
from contextlib import redirect_stderr
from datetime import date
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).resolve().parent.parent / "update-fund-returns.py"
spec = importlib.util.spec_from_file_location("update_fund_returns", SCRIPT)
updater = importlib.util.module_from_spec(spec)
spec.loader.exec_module(updater)

# Same layout as `pdftotext -layout` output of a Vanguard UCITS ETF factsheet
# (synthetic values).
FACTSHEET = """
Factsheet | 30 September 2026
Vanguard FTSE All-World UCITS ETF
Inception date: 23 July 2019
Legal entity      Investment method      ISIN            Dividends
Irish             Physical               IE00BK5BQT80    Accumulating
                                                         Year to                                              Since
Annualised performance**     1 month    Quarter          date      1 year    3 years    5 years   10 years   inception
Fund (Net of expenses)        -1.16%      1.64%        13.00%      16.71%     21.65%     11.56%          —      12.93%

Benchmark                     -1.18%      1.61%        12.93%      16.66%     21.65%     11.57%     12.35%      12.94%
Performance and Data is calculated on closing NAV as at 30 September 2026.
performance is NAV to NAV. Basis of index performance is total return. All performance is calculated in USD, net of fees.
"""


class VanguardFactsheetTest(unittest.TestCase):
    def test_reads_fund_row_dates_and_currency(self):
        sheet = updater.parse_vanguard(FACTSHEET, "IE00BK5BQT80")
        self.assertEqual(sheet["asOf"], date(2026, 9, 30))
        self.assertEqual(sheet["inception"], date(2019, 7, 23))
        self.assertEqual(sheet["currency"], "USD")
        self.assertEqual(sheet["values"]["3 years"], 21.65)
        self.assertEqual(sheet["values"]["Since inception"], 12.93)
        self.assertEqual(sheet["values"]["1 month"], -1.16)
        self.assertNotIn("10 years", sheet["values"])  # "—" means not yet available

    def test_rejects_the_wrong_fund_and_changed_layouts(self):
        with self.assertRaises(updater.FactsheetError):
            updater.parse_vanguard(FACTSHEET, "IE00B3RBWM25")
        with self.assertRaises(updater.FactsheetError):
            updater.parse_vanguard(FACTSHEET.replace("     12.93%\n\nBenchmark", "\n\nBenchmark"), "IE00BK5BQT80")
        with self.assertRaises(updater.FactsheetError):
            updater.parse_vanguard(FACTSHEET.replace("21.65%     11.56%", "21,65%     11.56%", 1), "IE00BK5BQT80")
        with self.assertRaises(updater.FactsheetError):
            updater.parse_vanguard(FACTSHEET.replace("calculated on closing NAV", "calculated on NAV"), "IE00BK5BQT80")

    def test_period_start_dates(self):
        self.assertEqual(updater.years_before(date(2026, 9, 30), 3), date(2023, 9, 30))
        self.assertEqual(updater.years_before(date(2028, 2, 29), 1), date(2027, 2, 28))

    def test_rendered_module_exports_the_references(self):
        text = updater.render([{"symbols": ["X"], "name": "Fund"}])
        self.assertIn("const fundReturnReferences = [", text)
        self.assertIn("module.exports = { fundReturnReferences }", text)


class FetchTest(unittest.TestCase):
    def test_retries_transient_upstream_errors(self):
        with mock.patch.object(
            updater.urllib.request, "urlopen", side_effect=[http_error(503), response(b"%PDF")]
        ), mock.patch.object(updater.time, "sleep") as sleep:
            self.assertEqual(updater.fetch("https://example.test/fund"), b"%PDF")
        sleep.assert_called_once()

    def test_retries_network_errors(self):
        with mock.patch.object(
            updater.urllib.request, "urlopen",
            side_effect=[urllib.error.URLError("timed out"), response(b"%PDF")],
        ), mock.patch.object(updater.time, "sleep"):
            self.assertEqual(updater.fetch("https://example.test/fund"), b"%PDF")

    def test_retries_read_timeouts(self):
        with mock.patch.object(
            updater.urllib.request, "urlopen",
            side_effect=[timed_out_response(), response(b"%PDF")],
        ), mock.patch.object(updater.time, "sleep") as sleep:
            self.assertEqual(updater.fetch("https://example.test/fund"), b"%PDF")
        sleep.assert_called_once()

    def test_retries_truncated_reads(self):
        with mock.patch.object(
            updater.urllib.request, "urlopen",
            side_effect=[truncated_response(), response(b"%PDF")],
        ), mock.patch.object(updater.time, "sleep") as sleep:
            self.assertEqual(updater.fetch("https://example.test/fund"), b"%PDF")
        sleep.assert_called_once()

    def test_gives_up_when_read_timeouts_persist(self):
        with mock.patch.object(
            updater.urllib.request, "urlopen",
            side_effect=[timed_out_response() for _ in range(updater.FETCH_ATTEMPTS)],
        ) as urlopen, mock.patch.object(updater.time, "sleep"), redirect_stderr(io.StringIO()) as err:
            with self.assertRaises(TimeoutError):
                updater.fetch("https://example.test/fund")
        self.assertEqual(urlopen.call_count, updater.FETCH_ATTEMPTS)
        self.assertIn("https://example.test/fund failed (The read operation timed out)", err.getvalue())

    def test_gives_up_when_transient_errors_persist(self):
        with mock.patch.object(
            updater.urllib.request, "urlopen", side_effect=http_error(503)
        ) as urlopen, mock.patch.object(updater.time, "sleep"):
            with self.assertRaises(urllib.error.HTTPError):
                updater.fetch("https://example.test/fund")
        self.assertEqual(urlopen.call_count, updater.FETCH_ATTEMPTS)

    def test_does_not_retry_permanent_errors(self):
        with mock.patch.object(
            updater.urllib.request, "urlopen", side_effect=http_error(404)
        ) as urlopen, mock.patch.object(updater.time, "sleep") as sleep:
            with self.assertRaises(urllib.error.HTTPError):
                updater.fetch("https://example.test/missing.pdf")
        self.assertEqual(urlopen.call_count, 1)
        sleep.assert_not_called()


def http_error(code: int) -> urllib.error.HTTPError:
    return urllib.error.HTTPError("https://example.test/fund", code, "error", {}, None)


def response(body: bytes) -> mock.MagicMock:
    handle = mock.MagicMock()
    handle.read.return_value = body
    handle.__enter__.return_value = handle
    return handle


def timed_out_response() -> mock.MagicMock:
    handle = response(b"")
    handle.read.side_effect = TimeoutError("The read operation timed out")
    return handle


def truncated_response() -> mock.MagicMock:
    handle = response(b"")
    handle.read.side_effect = http.client.IncompleteRead(b"%PDF")
    return handle


if __name__ == "__main__":
    unittest.main()
