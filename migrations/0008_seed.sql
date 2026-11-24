-- +goose Up
INSERT INTO settings (key, value) VALUES
 ('hold_minutes',          '10'),
 ('max_seats_per_booking', '5'),
 ('low_seats',             '{"count":5,"percent":20}'),
 ('refund_tiers',          '[{"min_hours":168,"percent":100,"kind":"cash"},{"min_hours":48,"percent":50,"kind":"cash"},{"min_hours":0,"percent":50,"kind":"voucher"}]'),
 ('contact',               '{"email":"","whatsapp":"","phone":""}'),
 ('payment_support_hours', '""'),
 ('launch_mode',           '"sandbox"')
ON CONFLICT (key) DO NOTHING;

INSERT INTO faqs (question, answer, sort_order, is_published) VALUES
 ('How do I pay for an event?', 'Pay with M-Pesa. After you choose seats you get a prompt on your phone. Enter your M-Pesa PIN to confirm.', 10, true),
 ('How long are my seats held?', 'Seats are held for 10 minutes while you pay. After that they go back on sale.', 20, true),
 ('Where is my ticket?', 'Open My bookings after paying. Each seat has its own QR code. Show it at the entrance.', 30, true),
 ('Can I get a refund?', 'Refunds follow the policy on the Refunds page. The amount depends on how long before the event you cancel.', 40, true),
 ('I paid but have no ticket. What now?', 'Use Report a payment problem and give your M-Pesa code. We check it and get back to you.', 50, true);

-- +goose Down
DELETE FROM faqs;
DELETE FROM settings WHERE key IN ('hold_minutes', 'max_seats_per_booking', 'low_seats', 'refund_tiers', 'contact', 'payment_support_hours', 'launch_mode');
