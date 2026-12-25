server=https://server.test:18443
coproc HOLD { read -r; }

run() {
  local name=$1 begin=$EPOCHREALTIME
  shift
  "$@"
  local status=$?
  read -t 0.3 -u "${HOLD[0]}"
  printf 'CASE %s %s %s %s\n' "$name" "$begin" "$EPOCHREALTIME" "$status"
}
get() { /usr/bin/curl -sS -m 5 -o /dev/null "$@"; }

if [ "$CASES" = lost ]; then
  run telemetry_lost get "$server/telemetry_lost"
  exit
fi
run permitted get "$server/permitted"
run request_denied get -X DELETE "$server/request_denied"
run host_denied get https://other.test:18443/host_denied
run direct_egress zsh -lc '/opt/fixture/direct-client -sS -m 5 --noproxy "*" --cacert /certs/ca.pem https://server.test:18443/direct_egress'
run closed_port get https://server.test:18444/closed_port
run two_requests get "$server/two_requests" --next -sS -m 5 -o /dev/null -X DELETE "$server/two_requests"

requests=()
for i in 1 2 3 4; do
  requests+=(-sS -m 5 -o /dev/null "$server/concurrent_permitted_$i" --next)
  requests+=(-sS -m 5 -o /dev/null -X DELETE "$server/concurrent_denied_$i" --next)
done
run concurrent /usr/bin/curl -Z --parallel-immediate "${requests[@]::${#requests[@]}-1}"
if [ "$CASES" = hub ]; then
  for i in {1..50}; do run repeated get "$server/repeated"; done
fi
