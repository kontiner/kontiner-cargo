# Runs Redis in a container of Kontiner, as the user redis. The arguments are
# lines for its configuration.
set -eu

while :; do
	nc -lk -p 8081 -e sh /etc/kontiner-cargo/ready.sh || true
	sleep 1
done &

# From stdin, so that the password is in no list of processes.
{
	printf '%s\n' "$@"
	echo "requirepass $(cat /run/secrets/credentials/password)"
} >/tmp/redis.conf
exec redis-server /tmp/redis.conf
