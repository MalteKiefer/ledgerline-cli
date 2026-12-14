// Exercise the actual browser implementation with synthetic data and no network.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';
import { resolve } from 'node:path';

const moduleURL = name => pathToFileURL(resolve(process.argv[2], 'resources/js', name));
const input = JSON.parse(readFileSync(0, 'utf8'));
let record = input.vault;
globalThis.document = { querySelector: () => null };
globalThis.fetch = async (url, { method = 'GET', body } = {}) => {
    assert.equal(url, '/vault');
    if (method === 'GET') return Response.json(record);
    assert.equal(method, 'POST');
    record = { ...JSON.parse(body), configured: true, version: 0 };
    return Response.json({ configured: true, version: 0 });
};
const { Vault } = await import(moduleURL('vault.js'));
const { padBlob } = await import(moduleURL('shared/padme.js'));
const { readRoot } = await import(moduleURL('shared/store-scope.js'));
const scope = 'module/todos';
if (!record) {
    await Vault.setup(input.password);
    const enc = Vault.encryptContent(new TextEncoder().encode('from browser'), { name: 'sample.txt', mime: 'text/plain' });
    const blob = Buffer.from(await (await padBlob(enc.blob)).arrayBuffer()).toString('base64');
    const root = Vault.sealManifest({ scope, data: { v: 3, todos: [{ title: 'München' }] } });
    process.stdout.write(JSON.stringify({ vault: record, root, blob, key: enc.encFileKey }));
} else {
    await Vault.unlock(input.password);
    assert.equal(readRoot(scope, Vault.openManifest(input.root)).todos[0].title, 'Zürich');
    assert.equal(new TextDecoder().decode(Vault.decryptFile(Buffer.from(input.blob, 'base64'), input.key)), 'from CLI');
}
