import { afterAll, vi } from 'vitest';

// Reuse the jsdom worker, but reload app modules so file-specific mocks and state start fresh.
vi.resetModules();
sessionStorage.clear();
localStorage.clear();

// Preact defers useEffect callbacks (and their cleanups) to the next frame, or a 100 ms timer when there is no frame.
// A test file that ends right after a render can leave one queued; if it fires after Vitest tears down jsdom it
// throws "window is not defined" as an unhandled error and fails the run even though every test passed. Let any
// queued effect run while the environment still exists.
afterAll(() => new Promise((resolve) => setTimeout(resolve, 150)));
