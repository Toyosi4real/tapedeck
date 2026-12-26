import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

// The result is compiled into the Go program, so the finished tool is one file.
export default defineConfig({
  root: import.meta.dirname,
  plugins: [react(), { name: 'keep-folder', generateBundle() { this.emitFile({ type: 'asset', fileName: '.gitkeep', source: '' }); } }],
  build: { outDir: '../../proxy/internal/ui/dist', emptyOutDir: true },
  server: { host: '127.0.0.1', port: 5174 },
});
