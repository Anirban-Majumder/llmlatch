// Creates the CommonJS version, for projects that still use require().
import { copyFileSync, readFileSync, writeFileSync } from 'node:fs';

const names = [];
const code = readFileSync('index.js', 'utf8').replace(/^export (?=(?:async )?function (\w+))/gm, (_, name) => {
  names.push(name);
  return '';
});
writeFileSync('index.cjs', `${code}\nmodule.exports = { ${names.join(', ')} };\n`);
copyFileSync('index.d.ts', 'index.d.cts');
