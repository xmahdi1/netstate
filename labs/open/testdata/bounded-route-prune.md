# Bounded route prune result

FRRouting 10.5.1-1ubuntu4.1 on Linux 7.0.0-42-generic, in isolated namespaces. The Go test also ran with the race detector.

~~~text
Planning refused with three missing boundary fields.
Approval refused without ownership.
Prune refused with a dependent route present. No operations dispatched.
Applied one exact prune of 198.51.102.0/24. FRRouting retained ip route 198.51.100.0/24 203.0.113.2 transit. Fresh plan: 0 changes, 0 blockers.
PASS: Exact kernel route removed. Existing forwarding and management stayed reachable.
~~~
