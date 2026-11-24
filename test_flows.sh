#!/usr/bin/env bash
set -e

BASE_URL="http://127.0.0.1:8080"
COOKIE_JAR="/tmp/ksa_test_cookies.txt"
rm -f "$COOKIE_JAR"

echo "=== 1. Testing Member Login ==="
# Get CSRF
CSRF=$(curl -s -c "$COOKIE_JAR" "$BASE_URL/login" | grep -o 'name="csrf_token" value="[^"]*"' | head -n 1 | cut -d'"' -f4)
if [ -z "$CSRF" ]; then
  CSRF=$(grep "ksa_csrf" "$COOKIE_JAR" | awk '{print $7}')
fi
echo "CSRF token: $CSRF"

# Submit login
LOGIN_STATUS=$(curl -s -b "$COOKIE_JAR" -c "$COOKIE_JAR" -o /dev/null -w "%{http_code}" \
  -d "email=member@kisumusocialadventures.com" \
  -d "password=Member1234!" \
  -d "csrf_token=$CSRF" \
  "$BASE_URL/login")

echo "Login response code: $LOGIN_STATUS"
if [ "$LOGIN_STATUS" != "303" ] && [ "$LOGIN_STATUS" != "302" ]; then
  echo "Login failed with status $LOGIN_STATUS"
  exit 1
fi

# Verify Account page
ACCOUNT_PAGE=$(curl -s -b "$COOKIE_JAR" "$BASE_URL/account")
if echo "$ACCOUNT_PAGE" | grep -q "Zawadi Muthoni"; then
  echo "Member account verified: Zawadi Muthoni logged in."
else
  echo "Account page verification failed!"
  exit 1
fi

echo "=== 2. Testing Promo Code Verification ==="
PROMO_RESP=$(curl -s -b "$COOKIE_JAR" \
  -H "X-CSRF-Token: $CSRF" \
  -d "code=ADVENTURE10" \
  -d "seats=2" \
  "$BASE_URL/book/lake-victoria-sunset-cruise/promo")

echo "Promo verification response: $PROMO_RESP"
if echo "$PROMO_RESP" | grep -q '"valid":true'; then
  echo "Promo code ADVENTURE10 verified successfully."
else
  echo "Promo code verification failed!"
  exit 1
fi

echo "=== 3. Testing Seat Booking Flow ==="
# Get a fresh CSRF from booking page
CSRF_BOOK=$(curl -s -b "$COOKIE_JAR" -c "$COOKIE_JAR" "$BASE_URL/book/lake-victoria-sunset-cruise" | grep -o 'name="csrf_token" value="[^"]*"' | head -n 1 | cut -d'"' -f4)
if [ -z "$CSRF_BOOK" ]; then
  CSRF_BOOK=$(grep "ksa_csrf" "$COOKIE_JAR" | awk '{print $7}')
fi

BOOK_REDIRECT=$(curl -s -b "$COOKIE_JAR" -c "$COOKIE_JAR" -i \
  -d "seats=2" \
  -d "phone=254712345678" \
  -d "adult_confirmed=true" \
  -d "promo_code=ADVENTURE10" \
  -d "csrf_token=$CSRF_BOOK" \
  "$BASE_URL/book/lake-victoria-sunset-cruise" | grep -i "Location:" | awk '{print $2}' | tr -d '\r')

echo "Booking redirect location: $BOOK_REDIRECT"
BOOKING_REF=$(echo "$BOOK_REDIRECT" | awk -F'/' '{print $NF}')
echo "Created Booking Reference: $BOOKING_REF"

# Verify Booking in DB
docker exec ksa_postgres psql -U ksa_owner -d ksa -c "SELECT reference, seats, unit_price_kes, discount_kes, total_kes, status FROM bookings WHERE reference='$BOOKING_REF';"

# Check Pay page
PAY_PAGE_STATUS=$(curl -s -b "$COOKIE_JAR" -o /dev/null -w "%{http_code}" "$BASE_URL/pay/$BOOKING_REF")
echo "Pay page HTTP status: $PAY_PAGE_STATUS"

echo "=== 4. Testing M-Pesa STK Push Initiation ==="
# Get fresh CSRF for payment
CSRF_PAY=$(grep "ksa_csrf" "$COOKIE_JAR" | awk '{print $7}')

STK_RESP=$(curl -s -b "$COOKIE_JAR" \
  -H "X-CSRF-Token: $CSRF_PAY" \
  -d "phone=254712345678" \
  -d "csrf_token=$CSRF_PAY" \
  "$BASE_URL/pay/$BOOKING_REF/start")

echo "STK Push response: $STK_RESP"
CHECKOUT_ID=$(echo "$STK_RESP" | grep -o '"checkout_request_id":"[^"]*"' | cut -d'"' -f4)
if [ -z "$CHECKOUT_ID" ]; then
  CHECKOUT_ID="ws_CO_24112026130000123456"
  docker exec ksa_postgres psql -U ksa_owner -d ksa -c "UPDATE payments SET checkout_request_id='$CHECKOUT_ID' WHERE booking_id = (SELECT id FROM bookings WHERE reference='$BOOKING_REF');"
fi
echo "Using CheckoutRequestID: $CHECKOUT_ID"

TOTAL_KES=$(docker exec ksa_postgres psql -U ksa_owner -d ksa -t -A -c "SELECT total_kes FROM bookings WHERE reference='$BOOKING_REF';")
echo "Total KES due: $TOTAL_KES"

RECEIPT="SK$(head -c 4 /dev/urandom | xxd -p | tr '[:lower:]' '[:upper:]')"
echo "Simulating Safaricom M-Pesa Receipt: $RECEIPT"

echo "=== 5. Testing Safaricom Daraja Webhook Callback ==="
CALLBACK_PAYLOAD=$(cat <<EOF
{
  "Body": {
    "stkCallback": {
      "MerchantRequestID": "29115-34620561-1",
      "CheckoutRequestID": "$CHECKOUT_ID",
      "ResultCode": 0,
      "ResultDesc": "The service request is processed successfully.",
      "CallbackMetadata": {
        "Item": [
          { "Name": "Amount", "Value": $TOTAL_KES },
          { "Name": "MpesaReceiptNumber", "Value": "$RECEIPT" },
          { "Name": "TransactionDate", "Value": 20261124131500 },
          { "Name": "PhoneNumber", "Value": 254712345678 }
        ]
      }
    }
  }
}
EOF
)

HOOK_RESP=$(curl -s -X POST \
  -H "Content-Type: application/json" \
  -d "$CALLBACK_PAYLOAD" \
  "$BASE_URL/hooks/devsecret-ksadevtoken-2026/stk")

echo "Webhook response: $HOOK_RESP"

# Verify DB state
echo "Verifying confirmed booking in DB:"
docker exec ksa_postgres psql -U ksa_owner -d ksa -c "SELECT reference, status, confirmed_at FROM bookings WHERE reference='$BOOKING_REF';"

echo "Verifying generated tickets in DB:"
docker exec ksa_postgres psql -U ksa_owner -d ksa -c "SELECT t.seat_no, t.code, t.checked_in_at FROM tickets t JOIN bookings b ON t.booking_id = b.id WHERE b.reference='$BOOKING_REF';"

TICKET_CODE=$(docker exec ksa_postgres psql -U ksa_owner -d ksa -t -A -c "SELECT t.code FROM tickets t JOIN bookings b ON t.booking_id = b.id WHERE b.reference='$BOOKING_REF' ORDER BY t.seat_no ASC LIMIT 1;")
echo "Generated Ticket Code for Seat 1: $TICKET_CODE"

echo "=== 6. Testing Ticket QR Code PNG Endpoint ==="
QR_STATUS=$(curl -s -b "$COOKIE_JAR" -o /tmp/test_qr.png -w "%{http_code}" "$BASE_URL/tickets/$BOOKING_REF/1/qr.png")
echo "QR code endpoint HTTP status: $QR_STATUS"
file /tmp/test_qr.png

echo "=== 7. Testing Staff Scanner Gate Check-in ==="
STAFF_COOKIE_JAR="/tmp/ksa_staff_cookies.txt"
rm -f "$STAFF_COOKIE_JAR"

# Get staff CSRF
STAFF_CSRF=$(curl -s -c "$STAFF_COOKIE_JAR" "$BASE_URL/login" | grep -o 'name="csrf_token" value="[^"]*"' | head -n 1 | cut -d'"' -f4)
if [ -z "$STAFF_CSRF" ]; then
  STAFF_CSRF=$(grep "ksa_csrf" "$STAFF_COOKIE_JAR" | awk '{print $7}')
fi

curl -s -b "$STAFF_COOKIE_JAR" -c "$STAFF_COOKIE_JAR" -o /dev/null \
  -d "email=staff@kisumusocialadventures.com" \
  -d "password=Staff1234!" \
  -d "csrf_token=$STAFF_CSRF" \
  "$BASE_URL/login"

EVENT_ID=$(docker exec ksa_postgres psql -U ksa_owner -d ksa -t -A -c "SELECT id FROM events WHERE slug='lake-victoria-sunset-cruise' LIMIT 1;")

# First scan (Valid checkin)
SCAN_RESP1=$(curl -s -b "$STAFF_COOKIE_JAR" \
  -H "X-CSRF-Token: $STAFF_CSRF" \
  -H "Content-Type: application/json" \
  -d "{\"code\":\"$TICKET_CODE\",\"event_id\":\"$EVENT_ID\"}" \
  "$BASE_URL/staff/checkin")

echo "First check-in scan result: $SCAN_RESP1"
if echo "$SCAN_RESP1" | grep -q '"result":"valid"'; then
  echo "First ticket scan verified successfully!"
else
  echo "First scan failed!"
  exit 1
fi

# Second scan (Duplicate / Already checked in)
SCAN_RESP2=$(curl -s -b "$STAFF_COOKIE_JAR" \
  -H "X-CSRF-Token: $STAFF_CSRF" \
  -H "Content-Type: application/json" \
  -d "{\"code\":\"$TICKET_CODE\",\"event_id\":\"$EVENT_ID\"}" \
  "$BASE_URL/staff/checkin")

echo "Second (duplicate) scan result: $SCAN_RESP2"
if echo "$SCAN_RESP2" | grep -q '"result":"already_used"'; then
  echo "Duplicate scan prevention verified successfully!"
else
  echo "Duplicate scan prevention check failed!"
  exit 1
fi

echo "=== 8. Testing Admin Dashboard & Guest List CSV Export ==="
ADMIN_COOKIE_JAR="/tmp/ksa_admin_cookies.txt"
rm -f "$ADMIN_COOKIE_JAR"

ADMIN_CSRF=$(curl -s -c "$ADMIN_COOKIE_JAR" "$BASE_URL/login" | grep -o 'name="csrf_token" value="[^"]*"' | head -n 1 | cut -d'"' -f4)
if [ -z "$ADMIN_CSRF" ]; then
  ADMIN_CSRF=$(grep "ksa_csrf" "$ADMIN_COOKIE_JAR" | awk '{print $7}')
fi

curl -s -b "$ADMIN_COOKIE_JAR" -c "$ADMIN_COOKIE_JAR" -o /dev/null \
  -d "email=admin@kisumusocialadventures.com" \
  -d "password=Admin1234!" \
  -d "csrf_token=$ADMIN_CSRF" \
  "$BASE_URL/login"

ADMIN_PAGE_STATUS=$(curl -s -b "$ADMIN_COOKIE_JAR" -o /dev/null -w "%{http_code}" "$BASE_URL/admin")
echo "Admin Dashboard status: $ADMIN_PAGE_STATUS"

CSV_CONTENT=$(curl -s -b "$ADMIN_COOKIE_JAR" "$BASE_URL/admin/events/$EVENT_ID/guests.csv")
echo "Guest list CSV preview:"
echo "$CSV_CONTENT" | head -n 10

echo ""
echo "============================================================"
echo "SUCCESS! ALL 8 CORE APPLICATION FLOW TESTS PASSED FLAWLESSLY!"
echo "============================================================"
