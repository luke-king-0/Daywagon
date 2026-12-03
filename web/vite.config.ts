/// <reference types="vitest/config" />
import { defineConfig } from 'vite';
import preact from '@preact/preset-vite';

export default defineConfig({
  plugins: [preact()],
  server: {
    proxy: { '/api': 'http://localhost:8080' },
  },
  test: {
    environment: 'jsdom',
    isolate: false,
    setupFiles: ['./src/test-setup.ts'],
    // Allow the CSS contract tests to read both source stylesheets with ?raw.
    css: { include: [/(?:styles|responsive)\.css/] },
  },
});
