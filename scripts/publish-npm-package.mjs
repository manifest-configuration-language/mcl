#!/usr/bin/env node
import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";

const registry = "https://registry.npmjs.org";

function runNpmPublish(args) {
  return new Promise((resolve, reject) => {
    const child = spawn("npm", args, { stdio: "inherit" });
    child.once("error", reject);
    child.once("close", (code, signal) => {
      if (code === 0) return resolve();
      reject(new Error(`npm publish exited with code ${code ?? signal}`));
    });
  });
}

export async function publishNpmPackage({
  name,
  version,
  tarball,
  tag = "latest",
  fetchImpl = fetch,
  publish = runNpmPublish,
}) {
  if (!/^@[^/]+\/[^/]+$/.test(name) || !/^\d+\.\d+\.\d+(?:-[\w.-]+)?$/.test(version)) {
    throw new Error(`Invalid package identity: ${name}@${version}`);
  }

  const integrity = `sha512-${createHash("sha512")
    .update(await readFile(tarball))
    .digest("base64")}`;
  const metadataURL = `${registry}/${name.replace("/", "%2f")}/${version}`;
  const response = await fetchImpl(metadataURL, {
    headers: { accept: "application/vnd.npm.install-v1+json" },
    signal: AbortSignal.timeout(10_000),
  });

  if (response.status === 404) {
    await publish([
      "publish",
      tarball,
      "--registry",
      registry,
      "--access",
      "public",
      "--provenance",
      "--tag",
      tag,
    ]);
    return "published";
  }
  if (!response.ok) {
    throw new Error(
      `Registry metadata request failed with HTTP ${response.status} for ${name}@${version}`,
    );
  }

  const metadata = await response.json();
  if (metadata.name !== name || metadata.version !== version) {
    throw new Error(
      `Registry returned unexpected metadata identity for ${name}@${version}`,
    );
  }
  if (metadata.dist?.integrity !== integrity) {
    throw new Error(
      `${name}@${version} exists with different tarball integrity; refusing to overwrite`,
    );
  }

  return "already-published";
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [name, version, tarball] = process.argv.slice(2);
  if (!name || !version || !tarball) {
    throw new Error(
      "Usage: publish-npm-package.mjs <scoped-name> <version> <tarball>",
    );
  }

  const result = await publishNpmPackage({
    name,
    version,
    tarball,
    tag: process.env.NPM_TAG ?? "latest",
  });
  if (result === "already-published") {
    console.log(`${name}@${version} is already published with matching integrity`);
  }
}
