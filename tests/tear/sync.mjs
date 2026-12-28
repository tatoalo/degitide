import { gen, property } from "@anomaly/tear/pbt";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

// Compile once. Each generated history gets a fresh scheduler and SQLite DB.
const dir = mkdtempSync(join(tmpdir(), "degitide-tear-"));
const binary = join(dir, "scheduler.test");
try {
  execFileSync("go", ["test", "-c", "-o", binary, "../../internal/scheduler"]);
  const report = gen.constantFrom("ok", "empty", "missing", "null", "blank", "duplicate", "badDate", "noHoldings");
  const result = property(gen.array(report, { minLength: 1, maxLength: 12 }), (steps) => {
    const run = spawnSync(binary, ["-test.run=^TestSyncReportSequence$", "-test.timeout=15s"], {
      encoding: "utf8",
      env: { ...process.env, DEGITIDE_TEST_SYNC_STEPS: steps.join(",") },
    });
    if (run.error) throw run.error;
    if (run.status !== 0 || !run.stdout.includes("PASS"))
      throw new Error(run.stdout + run.stderr);
  }).check({ name: "sync publishes only complete reports", maxRuns: 200, testCommand: "npm test" });
  console.log(`Sync sequences passed: ${result.runs} (seed ${result.seed})`);
} finally {
  rmSync(dir, { recursive: true, force: true });
}
