#!/bin/sh
# Demo hook: a real one would reserve a unique test number. Prints JSON; its keys become {{variables}}.
echo "{\"phone_number\": \"+97150$(date +%s | tail -c 8)\"}"
