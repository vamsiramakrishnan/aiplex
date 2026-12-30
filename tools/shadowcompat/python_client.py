"""Exercise public SDK methods against the listening release handler."""
import json
import sys
from decimal import Decimal
from pathlib import Path

import httpx
from aiplex import Client

cfg = json.loads(Path(sys.argv[1]).read_text())
with httpx.Client(trust_env=False) as transport:
    client = Client(cfg["url"], "local-fixture", http_client=transport)
    assert len(client.preview_inspection(surface="surface")["hooks"]) == 1
    record = client.get_usage_record(cfg["record_id"])
    assert record.id == cfg["record_id"]
    assert record.cost.amount_minor == 14 and record.cost.scale == 6
    assert record.cost.amount == Decimal("0.000014")
    assert record.cost.currency == "USD" and record.cost.basis == "settled"
    assert record.usage.input_tokens == 3 and record.usage.output_tokens == 2
    assert record.usage.cache_read_tokens == 1 and record.usage.reasoning_tokens == 1
    assert record.usage.total_tokens == 6 and record.usage.cache_write_tokens is None
    assert any(r.get("shadow") for r in record.hooks["results"]) == (cfg["scenario"] == "enabled")
    assert record.hooks["decision"] == "transform" and not record.hooks.get("fail_open_used")
    assert not record.hooks.get("response_withheld")
    assert any(r.id == record.id for r in client.list_usage_records().records)
    assert client.explain_request(cfg["request_id"])["exchanges"]
    productivity = client.record_usage_productivity({"harness": "codex", "workflow_loop": "outer_loop", "tool_calls_accepted": 1})
    assert productivity.source == "reported" and productivity.hooks is None
    assert productivity.cost.basis == "unknown"
    # Capture an actual POST response for the validators. This endpoint does
    # not run hooks, even when shadow policies are enabled.
    response = transport.post(cfg["url"] + "/api/v1/usage/productivity", json={"harness":"codex", "tool_calls_accepted":1})
    assert response.status_code == 201
    Path(cfg["evidence"], "productivity.json").write_text(response.text)
print("Python: five public SDK operations passed; accounting and enforcement preserved")
