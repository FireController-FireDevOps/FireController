// Write {file: [test names]} for one extracted revision, using its own Vitest.
// Collection runs each test file but no test. See README.md in this folder.
import { writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const [root, output] = process.argv.slice(2);
const webapp = path.join(root, 'webapp');
const vitestNode = createRequire(path.join(webapp, 'package.json')).resolve('vitest/node');
const { createVitest } = await import(pathToFileURL(vitestNode));

// `node --test` cannot list tests, so Vitest collects those files too. Vite
// hands built-in modules straight to Node, so rewrite the import first.
const shim = `export { test as default, test, it, describe, describe as suite, beforeEach, afterEach,
  beforeAll as before, afterAll as after } from 'vitest';`;
const nodeTest = {
  name: 'collect-node-test',
  enforce: 'pre',
  config: ({ test }) => ({
    test: {
      // A cached module would skip the rewrite below.
      fsModuleCache: false,
      include: [...(test?.include ? [] : ['**/*.test.{ts,tsx}']), 'scripts/**/*.test.mjs', 'src/**/*.browser.mjs', '../tools/**/*.test.mjs'],
    },
  }),
  resolveId: (id) => (id === 'virtual:node-test' ? path.join(webapp, 'node-test-shim.js') : null),
  load: (id) => (id === path.join(webapp, 'node-test-shim.js') ? shim : null),
  transform: (code, id) =>
    /(?:\.test|\.browser)\.mjs$/.test(id) ? code.replace(/(from\s+)(['"])node:test\2/g, '$1$2virtual:node-test$2') : null,
};
const vitest = await createVitest('test', { root: webapp, watch: false, reporters: [{}] }, { logLevel: 'error', plugins: [nodeTest] });
const { testModules, unhandledErrors } = await vitest.collect([], { staticParse: false });
const files = {};
for (const module of testModules) {
  const errors = module.errors();
  for (const error of errors) console.error(`${module.moduleId}: ${error.message}`);
  const names = Array.from(module.children.allTests(), (test) => test.name);
  // Leaving a failed or empty file out reports it as unread, not as clean.
  if (names.length && !errors.length) files[path.relative(root, module.moduleId)] = names;
}
for (const error of unhandledErrors) console.error(error);
await vitest.close();
writeFileSync(output, JSON.stringify(files));
process.exit(unhandledErrors.length ? 1 : 0);
