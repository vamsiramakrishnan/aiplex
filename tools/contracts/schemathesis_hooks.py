"""Schemathesis hooks for the control-plane contract run (tools/contracts/schemathesis.sh).

Schemathesis 4.x (checked through 4.36.2) crashes while inferring resource
dependencies when an anyOf/oneOf alternative uses an OpenAPI 3.1 type list
such as ``"type": ["null", "object"]``: it tests the list for membership in
a set. The generated spec uses type lists for nullable objects, so the
analysis is patched to treat a nullable single type as that type. Nothing
else about generation or the checks changes.
"""

from schemathesis.specs.openapi.stateful.dependencies import schemas as _schemas

_original = _schemas._is_interesting_schema


def _is_interesting_schema(schema):
    kind = schema.get("type") if isinstance(schema, dict) else None
    if isinstance(kind, list):
        concrete = [t for t in kind if t != "null"]
        if len(concrete) != 1:
            return True
        schema = {**schema, "type": concrete[0]}
    return _original(schema)


_schemas._is_interesting_schema = _is_interesting_schema
