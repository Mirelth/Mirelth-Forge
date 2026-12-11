#!/usr/bin/env node
// Fill packaging manifests from dist-release/SHA256SUMS.txt.
//
// Usage: node scripts/gen_packaging.mjs [version]
//
// Reads the archives produced by scripts/build_release.sh and writes
// dist-release/packaging/{scoop,homebrew,winget}. Every required archive must
// be present, otherwise the script fails instead of emitting a partial manifest.
import fs from "node:fs";
import path from "node:path";
import process from "node:process";

const version = (process.argv[2] || "0.4.0").replace(/^v/, "");
const root = path.resolve(path.dirname(process.argv[1]), "..");
const dist = path.join(root, "dist-release");
const sumsPath = path.join(dist, "SHA256SUMS.txt");
if (!fs.existsSync(sumsPath)) {
  console.error(`missing ${sumsPath}; run scripts/build_release.sh ${version} first`);
  process.exit(1);
}

const sums = new Map();
for (const line of fs.readFileSync(sumsPath, "utf8").split(/\r?\n/)) {
  const m = line.trim().match(/^([0-9a-f]{64})\s+\*?(.+)$/i);
  if (m) sums.set(path.basename(m[2].trim()), m[1].toLowerCase());
}

const base = `https://github.com/Mirelth/Mirelth-Forge/releases/download/v${version}`;
const need = [
  "linux-amd64",
  "linux-arm64",
  "darwin-amd64",
  "darwin-arm64",
  "windows-amd64",
  "windows-arm64",
];
const info = {};
for (const target of need) {
  const ext = target.startsWith("windows") ? "zip" : "tar.gz";
  const name = `forge-${version}-${target}.${ext}`;
  const sha = sums.get(name);
  if (!sha) {
    console.error(`SHA256SUMS.txt has no hash for ${name}`);
    process.exit(1);
  }
  info[target] = { name, sha, url: `${base}/${name}` };
}

const outDir = path.join(dist, "packaging");
fs.mkdirSync(path.join(outDir, "scoop"), { recursive: true });
fs.mkdirSync(path.join(outDir, "homebrew"), { recursive: true });
fs.mkdirSync(path.join(outDir, "winget"), { recursive: true });

const scoop = {
  version,
  description: "Zero-CGO terminal AI coding agent powered by Mirelth-Synth v8.0",
  homepage: "https://github.com/Mirelth/Mirelth-Forge",
  license: "MIT",
  architecture: {
    "64bit": { url: info["windows-amd64"].url, hash: info["windows-amd64"].sha },
    arm64: { url: info["windows-arm64"].url, hash: info["windows-arm64"].sha },
  },
  bin: [["forge.exe", "forge"]],
  checkver: { github: "https://github.com/Mirelth/Mirelth-Forge" },
  autoupdate: {
    architecture: {
      "64bit": {
        url: "https://github.com/Mirelth/Mirelth-Forge/releases/download/v$version/forge-$version-windows-amd64.zip",
      },
      arm64: {
        url: "https://github.com/Mirelth/Mirelth-Forge/releases/download/v$version/forge-$version-windows-arm64.zip",
      },
    },
  },
};
fs.writeFileSync(path.join(outDir, "scoop", "forge.json"), JSON.stringify(scoop, null, 2) + "\n");

const formula = `class Forge < Formula
  desc "Zero-CGO terminal AI coding agent powered by Mirelth-Synth v8.0"
  homepage "https://github.com/Mirelth/Mirelth-Forge"
  version "${version}"
  license "MIT"

  on_macos do
    if Hardware::CPU.arm?
      url "${info["darwin-arm64"].url}"
      sha256 "${info["darwin-arm64"].sha}"
    else
      url "${info["darwin-amd64"].url}"
      sha256 "${info["darwin-amd64"].sha}"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "${info["linux-arm64"].url}"
      sha256 "${info["linux-arm64"].sha}"
    else
      url "${info["linux-amd64"].url}"
      sha256 "${info["linux-amd64"].sha}"
    end
  end

  def install
    bin.install "forge"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/forge --version")
  end
end
`;
fs.writeFileSync(path.join(outDir, "homebrew", "forge.rb"), formula);

const winget = `PackageIdentifier: Mirelth.Forge
PackageVersion: ${version}
PackageName: Forge
Publisher: Mirelth
License: MIT
ShortDescription: Zero-CGO terminal AI coding agent powered by Mirelth-Synth v8.0
PackageUrl: https://github.com/Mirelth/Mirelth-Forge
Tags:
  - ai
  - coding-agent
  - cli
Installers:
  - Architecture: x64
    InstallerUrl: ${info["windows-amd64"].url}
    InstallerType: zip
    NestedInstallerType: portable
    NestedInstallerFiles:
      - RelativeFilePath: forge-${version}-windows-amd64\\forge.exe
        PortableCommandAlias: forge
    InstallerSha256: ${info["windows-amd64"].sha.toUpperCase()}
  - Architecture: arm64
    InstallerUrl: ${info["windows-arm64"].url}
    InstallerType: zip
    NestedInstallerType: portable
    NestedInstallerFiles:
      - RelativeFilePath: forge-${version}-windows-arm64\\forge.exe
        PortableCommandAlias: forge
    InstallerSha256: ${info["windows-arm64"].sha.toUpperCase()}
ManifestType: singleton
ManifestVersion: 1.6.0
`;
fs.writeFileSync(path.join(outDir, "winget", "Mirelth.Forge.yaml"), winget);

console.log(`wrote packaging manifests for ${version} to ${outDir}`);
