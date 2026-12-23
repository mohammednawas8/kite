#!/bin/sh
# Demo hook: a real one would call the staging API, e.g.
#   curl -s -X POST "$STAGING_API/test-users" -d "{\"phone\": \"$KITE_VAR_PHONE_NUMBER\", \"type\": \"business\"}"
echo "{\"user_id\": \"usr_demo_${KITE_VAR_PHONE_NUMBER#+}\"}"
