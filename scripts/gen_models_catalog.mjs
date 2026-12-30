#!/usr/bin/env node
// Generates a compact offline model catalog from a models.dev snapshot.
//
// Usage:
//   node scripts/gen_models_catalog.mjs <catalog.json|.json.gz> <output.json[.gz]>
//
// The input may be models.dev's api.json or the gzipped snapshot bundled in a
// MiniMax Code distribution. Only public catalog metadata is copied.

import fs from "node:fs";
import zlib from "node:zlib";

const [input, output] = process.argv.slice(2);
if (!input || !output) {
  console.error("usage: node scripts/gen_models_catalog.mjs <catalog.json[.gz]> <output.json[.gz]>");
  process.exit(2);
}

const buf = fs.readFileSync(input);
const raw = input.endsWith(".gz") ? zlib.gunzipSync(buf) : buf;
const root = JSON.parse(raw.toString("utf8"));
const catalog = root.catalog ?? root;

const providers = [];
const models = [];

for (const [pid, p] of Object.entries(catalog)) {
  providers.push({
    id: pid,
    name: p.name ?? pid,
    api: p.api ?? "",
    env: Array.isArray(p.env) ? p.env : [],
    npm: p.npm ?? "",
    doc: p.doc ?? "",
  });
  for (const [mid, m] of Object.entries(p.models ?? {})) {
    const inputMods = m.modalities?.input ?? [];
    models.push({
      id: mid,
      provider: pid,
      name: m.name ?? mid,
      context: m.limit?.context ?? 0,
      output: m.limit?.output ?? 0,
      input: m.cost?.input ?? 0,
      output_cost: m.cost?.output ?? 0,
      cache_read: m.cost?.cache_read ?? 0,
      reasoning: !!m.reasoning,
      tool_call: !!m.tool_call,
      vision: inputMods.includes("image") || !!m.attachment,
    });
  }
}

providers.sort((a, b) => a.id.localeCompare(b.id));
models.sort((a, b) => a.provider.localeCompare(b.provider) || a.id.localeCompare(b.id));

const out = {
  source: root.source ?? "https://models.dev",
  updated_at: root.updatedAt ? new Date(root.updatedAt).toISOString() : "",
  etag: root.etag ?? "",
  providers,
  models,
};

const jsonBytes = Buffer.from(JSON.stringify(out), "utf8");
const written = output.endsWith(".gz") ? zlib.gzipSync(jsonBytes, { level: 9 }) : jsonBytes;
fs.writeFileSync(output, written);
console.log(`wrote ${providers.length} providers / ${models.length} models to ${output} (${written.length} bytes)`);
