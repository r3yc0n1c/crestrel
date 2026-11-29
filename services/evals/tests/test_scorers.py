from crestrel_evals.scorers import (
    compute_latency_percentiles,
    score_groundedness,
    score_json_schema,
    score_tool_call,
)


def test_score_json_schema():
    schema = {
        "type": "object",
        "required": ["order_id", "eligible"],
        "properties": {"order_id": {"type": "string"}, "eligible": {"type": "boolean"}},
    }
    ok, err = score_json_schema('{"order_id":"ORD-4092","eligible":true}', schema)
    assert ok and err is None

    bad_ok, bad_err = score_json_schema('{"order_id":"ORD-4092"}', schema)
    assert not bad_ok and "eligible" in (bad_err or "")


def test_score_tool_call():
    pred = [{"function": {"name": "get_order", "arguments": '{"order_id":"ORD-4092"}'}}]
    exp = [{"name": "get_order", "required_args": {"order_id": "ORD-4092"}}]
    ok, err = score_tool_call(pred, exp)
    assert ok and err is None

    bad_ok, _ = score_tool_call(pred, [{"name": "delete_user"}])
    assert not bad_ok


def test_score_groundedness_catches_hallucinations():
    obs = ["Order ORD-4092 was delivered for $149.00 under policy DOC-17."]
    ok, ungrounded = score_groundedness(
        "Order ORD-4092 cost $149.00 and qualifies under DOC-17.", obs
    )
    assert ok and ungrounded == []

    bad_ok, bad_tokens = score_groundedness(
        "Order ORD-9999 was refunded $888.00.", obs
    )
    assert not bad_ok and "ORD-9999" in bad_tokens and "$888.00" in bad_tokens

    # Partial token match must NOT bypass groundedness (e.g. ORD-409 vs ORD-4092, $14 vs $149.00).
    part_ok, part_tokens = score_groundedness(
        "Order ORD-409 refunded $14.", obs
    )
    assert not part_ok and "ORD-409" in part_tokens and "$14" in part_tokens

    # Unreachable judge URL must fail closed, never pass silently.
    j_ok, j_err = score_groundedness(
        "Order ORD-4092 cost $149.00.", obs, judge_url="http://127.0.0.1:1"
    )
    assert not j_ok and any(t.startswith("judge_error:") for t in j_err)


def test_latency_percentiles():
    pct = compute_latency_percentiles([1.0, 2.0, 3.0, 4.0, 10.0])
    assert pct["p50"] == 3.0
    assert pct["p95"] == 10.0
