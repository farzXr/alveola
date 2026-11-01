#!/usr/bin/env python3
"""Тесты scripts/govuln-gate.py: настоящий процесс гейта, govulncheck подставлен.

Запускается в make vuln перед самим гейтом: гейт, который разучился
блокировать, зелёным выглядит так же, как чистый отчёт.
"""

import json
import os
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
GATE = os.path.join(HERE, "govuln-gate.py")
TODAY = "2026-11-01"

HEADER = [{"config": {"protocol_version": "v1.0.0", "scan_level": "symbol"}}, {"SBOM": {"modules": []}}]


def osv(key, *aliases):
    return {"osv": {"id": key, "aliases": list(aliases)}}


def finding(key, function="Parse"):
    frame = {"module": "example.org/m", "version": "v1.0.0", "package": "example.org/m"}
    if function:
        frame["function"] = function
    return {"finding": {"osv": key, "trace": [frame]}}


def toml(key="GO-2026-1", until="2027-01-31", reason="причина"):
    lines = ["# комментарий", "", "[[IgnoredVulns]]", f'id = "{key}"']
    if until:
        lines.append(f"ignoreUntil = {until}")
    if reason:
        lines.append(f'reason = "{reason}"')
    return "\n".join(lines) + "\n"


class Gate(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)

    def run_gate(self, stream, config, rc=0, stderr=""):
        out = os.path.join(self.dir.name, "out.json")
        with open(out, "w", encoding="utf-8") as f:
            f.write(stream if isinstance(stream, str) else "\n".join(json.dumps(i) for i in stream))
        fake = os.path.join(self.dir.name, "govulncheck")
        with open(fake, "w", encoding="utf-8") as f:
            f.write(textwrap.dedent(f"""\
                #!/bin/sh
                [ "$1" = "-format" ] && [ "$2" = "json" ] || exit 99
                cat '{out}'
                echo '{stderr}' >&2
                exit {rc}
                """))
        os.chmod(fake, os.stat(fake).st_mode | stat.S_IEXEC)
        conf = os.path.join(self.dir.name, "osv-scanner.toml")
        if config is not None:
            with open(conf, "w", encoding="utf-8") as f:
                f.write(config)
        return subprocess.run(
            [sys.executable, GATE, "--config", conf, "--govulncheck", fake, "--today", TODAY, "./..."],
            capture_output=True, text=True, check=False)

    def test_clean_report(self):
        self.assertEqual(self.run_gate(HEADER, toml()).returncode, 0)

    def test_foreign_finding_blocks(self):
        done = self.run_gate(HEADER + [osv("GO-2026-2"), finding("GO-2026-2")], toml())
        self.assertEqual(done.returncode, 1)
        self.assertIn("GO-2026-2", done.stderr)

    def test_accepted_finding_passes(self):
        done = self.run_gate(HEADER + [osv("GO-2026-1"), finding("GO-2026-1")], toml())
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("принятый риск до 2027-01-31", done.stdout)

    def test_accepted_by_alias(self):
        done = self.run_gate(HEADER + [osv("GO-2026-3", "GO-2026-1"), finding("GO-2026-3")], toml())
        self.assertEqual(done.returncode, 0, done.stderr)

    def test_expired_entry_blocks(self):
        done = self.run_gate(HEADER + [osv("GO-2026-1"), finding("GO-2026-1")], toml(until="2026-10-31"))
        self.assertEqual(done.returncode, 1)
        self.assertIn("истёк", done.stderr)

    def test_entry_expires_on_its_date(self):
        # osv-scanner: дата без времени — полночь этого дня, в сам день запись уже не действует.
        done = self.run_gate(HEADER + [osv("GO-2026-1"), finding("GO-2026-1")], toml(until=TODAY))
        self.assertEqual(done.returncode, 1)

    def test_entry_without_term_or_reason_blocks(self):
        for config in (toml(until=None), toml(reason=None)):
            done = self.run_gate(HEADER + [osv("GO-2026-1"), finding("GO-2026-1")], config)
            self.assertEqual(done.returncode, 1, config)

    def test_accepted_does_not_cover_neighbour(self):
        stream = HEADER + [osv("GO-2026-1"), finding("GO-2026-1"), osv("GO-2026-2"), finding("GO-2026-2")]
        done = self.run_gate(stream, toml())
        self.assertEqual(done.returncode, 1)
        self.assertIn("GO-2026-2", done.stderr)
        self.assertNotIn("GO-2026-1 ", done.stderr)

    def test_module_level_finding_does_not_block(self):
        done = self.run_gate(HEADER + [osv("GO-2026-2"), finding("GO-2026-2", function=None)], toml())
        self.assertEqual(done.returncode, 0, done.stderr)

    def test_later_frame_counts(self):
        # govulncheck уточняет находку по ходу: сначала модуль, потом символ.
        stream = HEADER + [osv("GO-2026-2"), finding("GO-2026-2", function=None), finding("GO-2026-2")]
        self.assertEqual(self.run_gate(stream, toml()).returncode, 1)

    def test_govulncheck_failure_is_red(self):
        done = self.run_gate(HEADER, toml(), rc=1, stderr="no go.mod")
        self.assertEqual(done.returncode, 2)
        self.assertIn("no go.mod", done.stderr)

    def test_missing_binary_is_red(self):
        conf = os.path.join(self.dir.name, "c.toml")
        with open(conf, "w", encoding="utf-8") as f:
            f.write(toml())
        done = subprocess.run(
            [sys.executable, GATE, "--config", conf, "--govulncheck", "/нет/такого"],
            capture_output=True, text=True, check=False)
        self.assertEqual(done.returncode, 2)

    def test_empty_output_is_red(self):
        self.assertEqual(self.run_gate("", toml()).returncode, 2)

    def test_truncated_output_is_red(self):
        text = "\n".join(json.dumps(i) for i in HEADER) + '\n{"finding": {"osv": "GO-'
        self.assertEqual(self.run_gate(text, toml()).returncode, 2)

    def test_report_without_sbom_is_red(self):
        self.assertEqual(self.run_gate(HEADER[:1], toml()).returncode, 2)

    def test_unreadable_config_is_red(self):
        self.assertEqual(self.run_gate(HEADER, None).returncode, 2)

    def test_unknown_config_line_is_red(self):
        self.assertEqual(self.run_gate(HEADER, toml() + "ignoreUntill = 2027-01-31\n").returncode, 2)

    def test_real_config_parses(self):
        root = os.path.dirname(HERE)
        with open(os.path.join(root, "osv-scanner.toml"), encoding="utf-8") as f:
            done = self.run_gate(HEADER, f.read())
        self.assertEqual(done.returncode, 0, done.stderr)


if __name__ == "__main__":
    unittest.main()
