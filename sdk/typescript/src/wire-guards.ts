import { AiplexError } from './errors.js';
import { wireShapes } from './generated/wire-shapes.js';

interface Shape { properties?: Record<string, Shape>; items?: Shape }

// encoding/json's ASCII field-name folding also accepts Unicode long s and
// Kelvin sign. Unicode lowercasing covers Kelvin; long s needs an explicit fold.
export const foldWireKey = (key: string): string => key.toLowerCase().replace(/\u017f/g, 's');

/** Reject ambiguous modeled names; opaque maps and truly new fields stay opaque. */
export function assertCanonicalSpecification(kind: keyof typeof wireShapes, value: unknown): void {
  const visit = (value: unknown, shape: Shape, path: string) => {
    if (Array.isArray(value)) {
      if (shape.items) value.forEach((entry, i) => visit(entry, shape.items!, `${path}[${i}]`));
      return;
    }
    if (value === null || typeof value !== 'object' || !shape.properties) return;
    for (const [key, entry] of Object.entries(value)) {
      const folded = foldWireKey(key);
      if (!Object.hasOwn(shape.properties, key) && Object.hasOwn(shape.properties, folded)) {
        throw new AiplexError({ message: `field '${path}.${key}' must use canonical spelling '${folded}'`, code: 'decode_error' });
      }
      const child = shape.properties[key];
      if (child) visit(entry, child, `${path}.${key}`);
    }
  };
  visit(value, wireShapes[kind], kind);
}
