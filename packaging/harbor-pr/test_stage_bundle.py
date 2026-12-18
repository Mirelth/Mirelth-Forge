import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import stage_bundle  # noqa: E402


REPO_ROOT = Path(__file__).resolve().parents[2]


class StageBundleTest(unittest.TestCase):
    def test_stages_files_manifest_and_instructions(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "bundle"
            result = stage_bundle.stage_bundle(REPO_ROOT, out)

            self.assertFalse(result["dry_run"])
            files_dir = out / "files"
            agent = (files_dir / stage_bundle.DEFAULT_AGENT_DEST).read_text(encoding="utf-8")
            test = (files_dir / stage_bundle.DEFAULT_TEST_DEST).read_text(encoding="utf-8")
            docs = (files_dir / stage_bundle.DEFAULT_DOCS_DEST).read_text(encoding="utf-8")
            instructions = (out / "PATCH_INSTRUCTIONS.md").read_text(encoding="utf-8")
            pr_body = (out / "PR_BODY.md").read_text(encoding="utf-8")
            manifest_txt = (out / "MANIFEST.txt").read_text(encoding="utf-8")
            manifest_json = json.loads((out / "manifest.json").read_text(encoding="utf-8"))

            self.assertIn("parents[3]", agent)
            self.assertNotIn("parents[2]", agent)
            self.assertIn("from harbor.agents.installed.forge import (", test)
            self.assertIn('"harbor.agents.installed.forge.read_forge_build_info"', test)
            self.assertNotIn("eval.harbor", test)
            self.assertIn("harbor.agents.installed.forge:ForgeAgent", docs)
            self.assertNotIn("eval.harbor", docs)
            self.assertNotIn("eval/harbor", docs)
            self.assertNotIn("PYTHONPATH", docs)
            self.assertIn("python -m pytest tests/agents/installed/test_forge.py -q", docs)
            self.assertIn("--ak binary_path=<path>", docs)
            self.assertNotIn("build_linux_binary.ps1", docs)

            self.assertEqual(manifest_json["schema_version"], 1)
            self.assertFalse(manifest_json["live_pr_submitted"])
            self.assertEqual(len(manifest_json["files"]), 3)
            by_role = {f["role"]: f for f in manifest_json["files"]}
            self.assertEqual(by_role["agent"]["destination"], stage_bundle.DEFAULT_AGENT_DEST)
            self.assertEqual(by_role["test"]["destination"], stage_bundle.DEFAULT_TEST_DEST)
            self.assertEqual(by_role["docs"]["destination"], stage_bundle.DEFAULT_DOCS_DEST)
            self.assertEqual(by_role["agent"]["sha256"], stage_bundle._sha256(agent.encode()))
            self.assertTrue(any("parents" in n for n in by_role["agent"]["transformations"]))
            self.assertTrue(any("test import" in n for n in by_role["test"]["transformations"]))

            self.assertIn(stage_bundle.DEFAULT_AGENT_DEST, manifest_txt)
            self.assertIn("upstream PR submitted: false", manifest_txt)
            self.assertIn("Preconditions", instructions)
            self.assertIn("harbor.agents.installed.forge", instructions)
            self.assertIn("Pending live verification", pr_body)
            self.assertIn("do not fabricate", pr_body.lower())

    def test_custom_destinations_derive_module_and_parents_depth(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "bundle"
            result = stage_bundle.stage_bundle(
                REPO_ROOT,
                out,
                agent_dest="harbor/agents/installed/forge_custom.py",
                test_dest="tests/unit/test_forge_custom.py",
                docs_dest="docs/forge_custom.md",
            )
            agent = (out / "files/harbor/agents/installed/forge_custom.py").read_text(encoding="utf-8")
            test = (out / "files/tests/unit/test_forge_custom.py").read_text(encoding="utf-8")
            self.assertIn("parents[3]", agent)
            self.assertIn("from harbor.agents.installed.forge_custom import (", test)
            self.assertIn('"harbor.agents.installed.forge_custom.read_forge_build_info"', test)
            self.assertEqual(
                result["manifest"]["files"][1]["destination"], "tests/unit/test_forge_custom.py"
            )

    def test_dry_run_writes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "bundle"
            result = stage_bundle.stage_bundle(REPO_ROOT, out, dry_run=True)
            self.assertTrue(result["dry_run"])
            self.assertFalse(out.exists())
            self.assertEqual(len(result["files"]), 3)
            self.assertIn("PR_BODY.md", result["bundle_files"])

    def test_rejects_unsafe_destination(self):
        unsafe = [
            "../evil.py",
            "/abs/test.py",
            "C:/tmp/evil.py",
            "C:\\tmp\\evil.py",
            "C:evil.py",
            "c:relative.py",
            "//server/share/evil.py",
            "\\\\server\\share\\evil.py",
            "harbor/agents/installed/C:evil.py",
        ]
        with tempfile.TemporaryDirectory() as tmp:
            for bad in unsafe:
                with self.subTest(dest=bad):
                    with self.assertRaises(stage_bundle.BundleError):
                        stage_bundle.stage_bundle(REPO_ROOT, Path(tmp) / "b", agent_dest=bad)
            with self.assertRaises(stage_bundle.BundleError):
                stage_bundle.stage_bundle(REPO_ROOT, Path(tmp) / "b", test_dest="C:/test.py")

    def test_transform_docs_rejects_leftover_or_changed_source(self):
        with self.assertRaises(stage_bundle.BundleError):
            stage_bundle.transform_docs("no adapter reference here", stage_bundle.DEFAULT_AGENT_DEST)
        readme = (REPO_ROOT / "eval/harbor/README.md").read_text(encoding="utf-8")
        with self.assertRaises(stage_bundle.BundleError):
            stage_bundle.transform_docs(
                readme + "\nleftover eval.harbor reference\n",
                stage_bundle.DEFAULT_AGENT_DEST,
            )

    def test_missing_source_fails_loudly(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            root.mkdir()
            with self.assertRaises(stage_bundle.BundleError):
                stage_bundle.stage_bundle(root, Path(tmp) / "bundle")

    def test_restaging_replaces_stale_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "bundle"
            stage_bundle.stage_bundle(REPO_ROOT, out)
            stale = out / "files" / "stale.txt"
            stale.write_text("old", encoding="utf-8")
            stage_bundle.stage_bundle(REPO_ROOT, out)
            self.assertFalse(stale.exists())
            self.assertTrue((out / "files" / stage_bundle.DEFAULT_AGENT_DEST).is_file())

    def test_cli_help_and_dry_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "cli-bundle"
            code = stage_bundle.main(
                ["--repo-root", str(REPO_ROOT), "--out", str(out), "--dry-run"]
            )
            self.assertEqual(code, 0)
            self.assertFalse(out.exists())


if __name__ == "__main__":
    unittest.main()
