import {readFileSync} from 'node:fs';
import Ajv2020 from 'ajv/dist/2020.js';

const cases = JSON.parse(readFileSync(process.argv[2], 'utf8'));
const out = [];
for (const item of cases) {
  const doc = JSON.parse(readFileSync(item.schema, 'utf8'));
  const ajv = new Ajv2020({strict:false,validateFormats:false,allErrors:true});
  // Keep additionalProperties:false exactly as released. Disabling format
  // checks permits the OpenAPI-specific uint64/int64 format names.
  const validate = ajv.compile({...doc, $ref:item.ref});
  const valid = validate(JSON.parse(readFileSync(item.file,'utf8')));
  if (valid !== item.expected) throw Error(JSON.stringify({item,errors:validate.errors}));
  const errors = validate.errors ?? [];
  const shadow = errors.filter(e=>e.keyword==='additionalProperties' && ['shadow','shadow_hooks'].includes(e.params.additionalProperty));
  const baseline = errors.filter(e=>e.keyword==='required' && e.params.missingProperty==='scale' && e.instancePath.endsWith('/cost'));
  if (Boolean(shadow.length) !== item.expectShadowFailure || Boolean(baseline.length) !== item.expectUnknownCostFailure || errors.length !== shadow.length + baseline.length) throw Error(JSON.stringify({item,errors}));
  out.push({case:item.name,valid,errors:validate.errors});
}
console.log(JSON.stringify(out));
