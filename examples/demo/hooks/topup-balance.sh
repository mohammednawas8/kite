#!/bin/sh
# Demo hook: parameters arrive as KITE_PARAM_<NAME> (and all of them as JSON in KITE_PARAMS).
echo "{\"balance\": \"${KITE_PARAM_AMOUNT:-0}\"}"
