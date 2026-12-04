import { readFile, writeFile } from 'node:fs/promises';
import openapiTS, { astToString } from 'openapi-typescript';

const schema = new URL('../../../schemas/control-plane/openapi.json', import.meta.url);
const target = new URL('../src/generated/control-plane.ts', import.meta.url);
const source = '// Generated from schemas/control-plane/openapi.json. Do not edit.\n' +
  '// Regenerate with npm --prefix sdk/typescript run generate:contract.\n\n' +
  astToString(await openapiTS(schema));
// Canonical-key guards use the same nested object inventory as the DTOs. They
// reject alternate spellings Go would decode as modeled fields, not extensions.
const document = JSON.parse(await readFile(schema, 'utf8'));
function shape(node) {
  if (node.$ref || node.oneOf || node.anyOf) throw new Error('Wire-key shape requires explicit traversal for schema unions/references');
  if (node.properties) return { properties: Object.fromEntries(Object.entries(node.properties).map(([key, value]) => [key, shape(value)])) };
  if (node.items) return { items: shape(node.items) };
  return {};
}
const shapes = Object.fromEntries(['AccessPoint', 'Budget'].map(name => [name, shape(document.components.schemas[name])]));
const serialized = JSON.stringify(shapes, null, 2);
const artifacts = [
  [target, source],
  [new URL('../src/generated/wire-shapes.ts', import.meta.url), `// Generated from the control-plane schema. Do not edit.\nexport const wireShapes = ${serialized} as const;\n`],
  [new URL('../../python/src/aiplex/_wire_shapes.py', import.meta.url), `# Generated from the control-plane schema. Do not edit.\nSHAPES = ${serialized}\n`],
];
if (process.argv.includes('--check')) {
  for (const [path, content] of artifacts) if (await readFile(path, 'utf8') !== content) throw new Error('Generated control-plane types/key guards are stale: run npm --prefix sdk/typescript run generate:contract');
  process.stdout.write('Generated control-plane types match the schema\n');
} else {
  for (const [path, content] of artifacts) await writeFile(path, content);
  process.stdout.write('Generated control-plane wire types\n');
}
