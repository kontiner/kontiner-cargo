# Succeeds if the port in the arguments takes connections.
use strict;
use warnings;
use IO::Socket::INET;

exit(IO::Socket::INET->new(PeerAddr => '127.0.0.1', PeerPort => $ARGV[0], Timeout => 2) ? 0 : 1);
