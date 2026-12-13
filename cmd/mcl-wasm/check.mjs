import assert from 'node:assert/strict';
import { readFile, stat } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const workspace = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const browserPackage = path.join(workspace, 'packages/browser');
const wasmPath = path.join(browserPackage, 'dist/mcl.wasm');
const wasmExecPath = path.join(browserPackage, 'dist/wasm_exec.js');

const [wasm, wasmStats, wasmExecStats] = await Promise.all([
  readFile(wasmPath),
  stat(wasmPath),
  stat(wasmExecPath),
]);

if (wasmStats.size === 0 || wasmExecStats.size === 0) {
  throw new Error('The Browser WebAssembly build produced an empty runtime artifact.');
}

if (!wasm.subarray(0, 4).equals(Buffer.from([0, 0x61, 0x73, 0x6d]))) {
  throw new Error('The Browser WebAssembly artifact has an invalid module header.');
}

const module = await WebAssembly.compile(wasm);
await import(pathToFileURL(wasmExecPath).href);

const go = new globalThis.Go();
const readyPromise = new Promise((resolve) => {
  Object.defineProperty(globalThis, 'mclWasmReady', {
    configurable: true,
    set(value) {
      Object.defineProperty(globalThis, 'mclWasmReady', {
        configurable: true,
        writable: true,
        value,
      });
      if (value === true) resolve();
    },
  });
});

const instance = await WebAssembly.instantiate(module, go.importObject);
const runPromise = go.run(instance).then(() => {
  throw new Error('MCL WebAssembly exited unexpectedly during check.');
});
await Promise.race([readyPromise, runPromise]);

for (const testCase of [
  { priority: '-2147483648', ok: true },
  { priority: '2147483647', ok: true },
  { priority: '-2147483649', ok: true },
  { priority: '2147483648', ok: true },
  { priority: '-9223372036854775808', ok: true },
  { priority: '9223372036854775807', ok: true },
  { priority: '-9223372036854775809', ok: false },
  { priority: '9223372036854775808', ok: false },
]) {
  const source = `import "std:lifecycle" as lifecycle

let options: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: ${testCase.priority}
  wait: false
  cleanup: []

let hook = lifecycle.attach({apiVersion: "v1", kind: "ConfigMap", metadata: {name: "sample"}}, options)
emit hook
`;
  const response = JSON.parse(
    globalThis.mclWasm.run(
      JSON.stringify({
        requestId: 1,
        operation: 'evaluate',
        source,
      }),
    ),
  );
  assert.equal(
    response.ok,
    testCase.ok,
    `WASM lifecycle.attach priority ${testCase.priority}: got ${JSON.stringify(response)}`,
  );
}

console.log(`Verified WebAssembly artifacts (${wasmStats.size} byte module, ${wasmExecStats.size} byte Go runtime).`);
process.exit(0);
