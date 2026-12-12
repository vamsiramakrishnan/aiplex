from anvil_payments import PaymentsClient

plan = PaymentsClient().get_payment(payment_id="pay_123", dry_run=True)
if (
    plan["operation"] != "payments.payments.get"
    or plan["method"] != "GET"
    or not plan["url"].endswith("/payments/pay_123")
):
    raise RuntimeError("Unexpected payment lookup plan")
