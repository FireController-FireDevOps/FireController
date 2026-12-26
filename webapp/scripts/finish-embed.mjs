// Finishes a build in internal/webui/assets, which Vite empties every time.
import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { brotliCompressSync, constants } from 'node:zlib';

const root = new URL('../../internal/webui/assets/', import.meta.url);
// The tracked placeholder keeps `go:embed all:assets` compiling without a build.
writeFileSync(fileURLToPath(new URL('.gitkeep', root)), '');
// Brotli copies of the scripts and styles, about a sixth smaller than gzip. Go
// has no Brotli writer, so they are made here and the service only sends them.
const assets = fileURLToPath(new URL('assets/', root));
for (const name of readdirSync(assets).filter((name) => /\.(?:js|css)$/.test(name))) {
  const data = readFileSync(assets + name);
  const params = { [constants.BROTLI_PARAM_QUALITY]: 11, [constants.BROTLI_PARAM_SIZE_HINT]: data.length };
  writeFileSync(`${assets}${name}.br`, brotliCompressSync(data, { params }));
}
