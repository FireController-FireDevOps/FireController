import { readdirSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { defineConfig, type Plugin } from 'vite';
import react from '@vitejs/plugin-react-swc';

// The demo is the ordinary website with one extra script in front of it, which
// answers every request from the made-up data in demo/. There is no server.
const entry = '/demo/main.ts';
// On the public copy the browser itself refuses any connection.
const headers = `/*
  Content-Security-Policy: default-src 'self'; connect-src 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'
  Referrer-Policy: no-referrer
  X-Content-Type-Options: nosniff
  X-Robots-Tag: noindex
/demo-files/*
  ! Content-Security-Policy
  Content-Security-Policy: sandbox; default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'self'
`;
const demo = (): Plugin => ({
  name: 'firecontroller-demo',
  transformIndexHtml: {
    order: 'pre',
    handler: (html, { filename }) => (filename.endsWith('demo.html') ? html : html.replace('/src/main.tsx', entry)),
  },
  configurePreviewServer(server) {
    // The website asks for this file to notice a new version; the demo has none.
    server.middlewares.use('/browser-build.json', (_request, response) => {
      response.statusCode = 404;
      response.end();
    });
  },
  generateBundle() {
    this.emitFile({ type: 'asset', fileName: '_headers', source: headers });
    const files = resolve(import.meta.dirname, 'demo/files');
    for (const name of readdirSync(files))
      this.emitFile({ type: 'asset', fileName: `demo-files/${name}`, source: readFileSync(resolve(files, name)) });
  },
});

const root = import.meta.dirname;
if (!readFileSync(resolve(root, 'index.html'), 'utf8').includes('/src/main.tsx'))
  throw new Error('index.html no longer starts /src/main.tsx, so the demo would open the real website.');
export default defineConfig({
  plugins: [react(), demo()],
  build: {
    outDir: '../dist/demo',
    emptyOutDir: true,
    rolldownOptions: { input: [resolve(root, 'index.html'), resolve(root, 'demo.html')] },
  },
  server: { host: '127.0.0.1', port: 4173, strictPort: true },
  preview: { host: '127.0.0.1', port: 4173, strictPort: true },
});
