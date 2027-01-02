# Answers HTTP on port 8081: 200 if the command in the arguments succeeds, 503
# if not. For images that have Perl and no nc.
use strict;
use warnings;
use IO::Socket::INET;

$SIG{PIPE} = 'IGNORE';
my $server = IO::Socket::INET->new(LocalPort => 8081, Listen => 5, ReuseAddr => 1) or die "port 8081: $!";
while (1) {
	my $client = $server->accept or next;
	eval {
		local $SIG{ALRM} = sub { die "slow\n" };
		alarm 4;
		while (my $line = <$client>) {
			last if $line =~ /^\r?$/; # the end of the request
		}
		my $status = system(@ARGV) == 0 ? '200 OK' : '503 Service Unavailable';
		print $client "HTTP/1.1 $status\r\nContent-Length: 0\r\nConnection: close\r\n\r\n";
	};
	alarm 0;
	close $client;
}
