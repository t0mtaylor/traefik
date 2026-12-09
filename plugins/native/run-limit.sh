#!/bin/sh
# run-limit.sh SECONDS CMD [ARGS...] - run CMD with a wall-clock limit (macOS has no timeout(1)). If the limit
# fires, CMD is killed, "INCONCLUSIVE: timed out after SECONDS s" is printed (on stdout, so it lands in the caller's
# log) and the exit status is 124. A mutant that times out is INCONCLUSIVE - neither "fails as it must" nor PASSED -
# unless its Makefile block declares expect-fail: timeout. m1-run #484: the unlimited-credit mutant spun 10 h 46 min.
s=${1:?seconds}; shift
perl -e 'my $s = shift; my $pid = fork(); die "fork: $!" unless defined $pid;
  if ($pid == 0) { exec @ARGV or exit 127; }
  local $SIG{ALRM} = sub { kill "KILL", $pid; waitpid($pid, 0); print "INCONCLUSIVE: timed out after $s s\n"; exit 124; };
  alarm $s; waitpid($pid, 0); alarm 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8);' "$s" "$@"
