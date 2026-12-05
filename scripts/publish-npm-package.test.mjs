import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { publishNpmPackage } from "./publish-npm-package.mjs";

const name = "@manifest-configuration-language/browser";
const version = "1.2.3";
const artifact = Buffer.from("benign mock package artifact");
const integrity = `sha512-${createHash("sha512").update(artifact).digest("base64")}`;

async function withTarball(run) {
  const directory = await mkdtemp(join(tmpdir(), "mcl-publish-test-"));
  const tarball = join(directory, "package.tgz");
  await writeFile(tarball, artifact);
  try {
    await run(tarball);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

test("publishes when exact-version metadata is absent", () =>
  withTarball(async (tarball) => {
    let args;
    const result = await publishNpmPackage({
      name,
      version,
      tarball,
      tag: "next",
      fetchImpl: async () => new Response(null, { status: 404 }),
      publish: async (receivedArgs) => {
        args = receivedArgs;
      },
    });
    assert.equal(result, "published");
    assert.deepEqual(args, [
      "publish",
      tarball,
      "--registry",
      "https://registry.npmjs.org",
      "--access",
      "public",
      "--provenance",
      "--tag",
      "next",
    ]);
  }));

test("skips when exact-version metadata matches artifact identity and integrity", () =>
  withTarball(async (tarball) => {
    let published = false;
    const result = await publishNpmPackage({
      name,
      version,
      tarball,
      fetchImpl: async () =>
        Response.json({ name, version, dist: { integrity } }),
      publish: async () => {
        published = true;
      },
    });
    assert.equal(result, "already-published");
    assert.equal(published, false);
  }));

test("fails without publishing when existing tarball integrity differs", () =>
  withTarball(async (tarball) => {
    await assert.rejects(
      publishNpmPackage({
        name,
        version,
        tarball,
        fetchImpl: async () =>
          Response.json({ name, version, dist: { integrity: "sha512-different" } }),
        publish: async () => assert.fail("must not publish an existing version"),
      }),
      /refusing to overwrite/,
    );
  }));

test("fails when exact-version metadata has a different package identity", () =>
  withTarball(async (tarball) => {
    await assert.rejects(
      publishNpmPackage({
        name,
        version,
        tarball,
        fetchImpl: async () =>
          Response.json({ name, version: "9.9.9", dist: { integrity } }),
        publish: async () => assert.fail("must not publish an existing version"),
      }),
      /unexpected metadata identity/,
    );
  }));

test("fails on registry errors other than a missing version", () =>
  withTarball(async (tarball) => {
    await assert.rejects(
      publishNpmPackage({
        name,
        version,
        tarball,
        fetchImpl: async () => new Response(null, { status: 503 }),
        publish: async () => assert.fail("must not publish after a registry error"),
      }),
      /HTTP 503/,
    );
  }));

test("surfaces direct npm publish failures", () =>
  withTarball(async (tarball) => {
    await assert.rejects(
      publishNpmPackage({
        name,
        version,
        tarball,
        fetchImpl: async () => new Response(null, { status: 404 }),
        publish: async () => {
          throw new Error("npm publish failed");
        },
      }),
      /npm publish failed/,
    );
  }));
