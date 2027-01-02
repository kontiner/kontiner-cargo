# Answers one HTTP request: 200 if PostgreSQL takes connections, 503 if not.
while read -r line; do
	[ "${#line}" -gt 1 ] || break # an empty line, with its \r, ends the request
done
if pg_isready -q -h 127.0.0.1 -t 2; then
	status='200 OK'
else
	status='503 Service Unavailable'
fi
printf 'HTTP/1.1 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n' "$status"
