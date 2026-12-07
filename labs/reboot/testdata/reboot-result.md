# Router reboot result

QEMU 10.2.1 with Linux 7.0.0-42-generic and iproute2 6.19.0 on AMD64.

~~~text
PASS: Management answered before reboot.
PASS: Serial console answered after reboot while management was down.
PASS: Management answered after recovery.
PASS: Kernel MTU was 1450 before the write returned.
PASS: The started operation survived reboot on disk.
PASS: Startup settings restored MTU 1400. Both enrollments were refused for the earlier run.
PASS: Replaying the old plan was refused.
PASS: Journal retained an interrupted run with an unknown operation and no readback.
~~~
