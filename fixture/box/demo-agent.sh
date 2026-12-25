# Makes the requests of one demo agent. All hosts are the test server.
coproc HOLD { read -r; }
pause() { read -t "$1" -u "${HOLD[0]}"; }
call() { /usr/bin/curl -sS -m 5 -o /dev/null -X "$1" ${3:+--data-raw "$3"} "https://$2"; }
file=$(printf 'x%.0s' {1..600})

while true; do
  case $ROLE in
    docs-writer)
      call POST api.anthropic.com/v1/messages "$file"; pause 2
      call GET api.github.com/repos/acme/docs; pause 2
      call POST content.dropboxapi.com/2/files/upload "$file"; pause 2
      call POST upload.example.com/drafts "$file"; pause 2 ;;
    triage-bot)
      call POST api.openai.com/v1/responses "$file"; pause 2
      call GET api.linear.app/graphql; pause 3
      call POST slack.com/api/chat.postMessage "$file"; pause 2
      call POST content.dropboxapi.com/2/files/upload "$file"; pause 3 ;;
    code-review)
      call GET github.com/acme/app/pull/7.diff; pause 2
      call POST api.anthropic.com/v1/messages "$file"; pause 2
      call PUT registry.npmjs.org/acme-app "$file"; pause 5 ;;
    invoice-bot)
      call POST api.openai.com/v1/responses "$file"; pause 5
      call GET api.github.com/repos/acme/invoices; pause 5 ;;
    release-notes)
      call GET api.github.com/repos/acme/app/releases; pause 2
      call GET api.github.com/repos/acme/app/commits; pause 2
      call POST api.openai.com/v1/responses "$file"; pause 2
      zsh -lc '/opt/fixture/direct-client -sS -m 5 -o /dev/null --noproxy "*" --cacert /certs/ca.pem https://updates.example.net/check'
      pause 10 ;;
  esac
done
