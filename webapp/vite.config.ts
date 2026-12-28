import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react-swc';

export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../internal/webui/assets',
    emptyOutDir: true,
    license: { fileName: 'third-party-licenses.txt' },
    // Libraries rarely change, so a browser keeps their file across releases and downloads only our own code again.
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: 'vendor', test: /[\\/]node_modules[\\/]/ },
            // Compress the workspace together even when several lazy pages share its imports.
            { name: 'app', tags: ['$initial'] },
          ],
        },
      },
    },
  },
  // Keep the browser's Host header so fcd's same-origin check accepts sign-in through the proxy.
  server: { proxy: { '/api': { target: 'http://127.0.0.1:8080', changeOrigin: false } } },
  test: { include: ['{src,demo}/**/*.test.{ts,tsx}'] },
});
