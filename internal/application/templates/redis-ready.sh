# Answers one HTTP request: 200 if Redis has loaded its data, 503 if not.
while read -r line; do
	[ "${#line}" -gt 1 ] || break # an empty line, with its \r, ends the request
done
if [ "$(REDISCLI_AUTH=$(cat /run/secrets/credentials/password) redis-cli -t 2 ping 2>/dev/null)" = PONG ]; then
	status='200 OK'
else
	status='503 Service Unavailable'
fi
printf 'HTTP/1.1 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n' "$status"
