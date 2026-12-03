"""Resource IDs must not change the endpoint selected by a public SDK method."""

import httpx
import pytest

from aiplex import Client


@pytest.mark.parametrize("resource_id", [
    ".", "..", "%2e%2e", "%252e%252e", "team/other", "team%2fother",
    "team%252fother", "team\\other", "%5c", "team\x00other", "team\r\nother",
    " team", "team ", "%invalid", "x" * 513,
])
def test_unsafe_resource_ids_are_rejected_before_dispatch(resource_id: str) -> None:
    requests: list[httpx.Request] = []

    def respond(request: httpx.Request) -> httpx.Response:
        requests.append(request)
        return httpx.Response(204)

    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://api.example", "test-token", http_client=transport)
        with pytest.raises(ValueError):
            client.delete_budget(resource_id, 1)
    assert requests == []


def test_safe_resource_id_is_encoded_and_deleted_at_its_own_endpoint() -> None:
    requests: list[httpx.Request] = []

    def respond(request: httpx.Request) -> httpx.Response:
        requests.append(request)
        return httpx.Response(204)

    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://api.example", "test-token", http_client=transport)
        client.delete_budget("team@apac:budget-1", 7)
    assert len(requests) == 1
    assert requests[0].url.raw_path == b"/api/v1/budgets/team%40apac%3Abudget-1"
    assert requests[0].headers["If-Match"] == "7"
