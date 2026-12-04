# SR Linux transport evaluation

## Lab release

- Nokia SR Linux `25.10.5-111`, Linux AMD64.
- Image `ghcr.io/nokia/srlinux@sha256:f3b5223966f53a4d0f719736d6e2623eba8b861bed2ad1d0fdc78cab75c54a1d`. Use the vendor image directly for a disposable lab. [Nokia image repository](https://github.com/nokia/srlinux-container-image) · [Release](https://github.com/nokia/srlinux-container-image/releases/tag/25.10.5-111)
- Tested with Linux `7.0.0-42-generic` in a QEMU 10.2.1 guest using software emulation and a 7220 IXR-D3 topology. QEMU had no external network adapter. A guest-only link connected the test client to the management interface. No interface or service port was published on the host.

## Client candidates

| Protocol | Go package examined | License | Evaluation focus |
| --- | --- | --- | --- |
| SSH | `golang.org/x/crypto/ssh` at `v0.59.0` | BSD-3-Clause | Explicit host-key pinning, bounded dial and handshake, session cancellation and CLI errors. |
| NETCONF | `github.com/scrapli/scrapligo` at `v1.4.3` | MIT | Explicit known-hosts file, bounded channel reads, hello and framing negotiation, and `rpc-error` detection. |
| NETCONF alternative | `github.com/netascode/go-netconf` at `v0.7.0` | MPL-2.0 | Source review. It wraps Scrapligo and adds automatic retries and reconnection. Its built-in strict key configuration uses the system known-hosts location. Use explicit trust and prohibit automatic replay of ambiguous writes before adopting any wrapper. |
| gNMI | `github.com/openconfig/gnmi` at `v0.14.1` with gRPC `v1.69.2` | Apache-2.0 | Generated client with verified TLS, explicit paths and encoding, RPC status, deadlines and caller cancellation. |

Versions identify the evaluation, with dependency selection and transitive review deferred to the implementation issue. [Go SSH](https://pkg.go.dev/golang.org/x/crypto/ssh) · [Scrapligo](https://pkg.go.dev/github.com/scrapli/scrapligo) · [Go NETCONF](https://pkg.go.dev/github.com/netascode/go-netconf) · [OpenConfig gNMI](https://pkg.go.dev/github.com/openconfig/gnmi/proto/gnmi)

## Observed results

- **gNMI.** A verified TLS connection completed `Capabilities` and a JSON_IETF `Get` of the configured system hostname. The target reported gNMI `0.10.0` and 301 model entries. An invalid path returned `InvalidArgument`. An untrusted issuing certificate failed verification, and invalid credentials returned `Unauthenticated`.
- **SSH.** The pinned host key allowed the fixed version query. An invalid CLI command produced a nonzero exit and a parse diagnostic. A different host key was rejected. Closing the connection on caller cancellation unblocked an idle shell in 6 ms.
- **NETCONF.** Both NETCONF 1.0 end-marker framing and NETCONF 1.1 chunked framing returned the running system hostname. Both returned a structured `rpc-error` for an invalid datastore. A filter that omitted the child node's YANG namespace returned `unknown-namespace`. A different SSH host key was rejected. The tested client exposes socket and operation timeouts. Its RPC API does not take a caller context.

On the guest link, an injected two-second delay made SSH fail after 309 ms and NETCONF session opening fail after 357 ms with a 300 ms budget. gNMI returned `DeadlineExceeded` after 304 ms with the same budget and `Canceled` after 102 ms when the caller canceled at 100 ms. These timings describe the lab checks.

## Reproduction outline

1. Start the pinned image on an isolated Linux lab host with an IXR-D3 topology. Bind the management network to a disposable client only, with no route to real devices or public listener. Use a disposable VM if the runtime requires host-level capabilities for the container. [Containerlab SR Linux documentation](https://containerlab.dev/manual/kinds/srl/)
2. Generate lab-only authentication material. Obtain the device SSH public key from the lab console and pin it for each SSH endpoint. Configure a matching TLS server certificate for gNMI and trust its issuing certificate explicitly in the client. Include the intended name or IP in certificate verification. [Nokia system management](https://documentation.nokia.com/srlinux/25-10/books/config-basics/system-management.html)
3. Enable the SSH CLI, a shell-disabled SSH endpoint for the NETCONF subsystem, and a TLS gNMI server on the management network instance. Run `show version` over SSH, read `/system/name/host-name` over gNMI, and use the filter below for NETCONF `get-config` on the running datastore. Exercise the invalid request and incorrect trust cases independently. [Nokia NETCONF](https://documentation.nokia.com/srlinux/25-10/books/system-mgmt/netconf.html) · [Nokia gNMI](https://documentation.nokia.com/srlinux/25-10/books/system-mgmt/gnmi.html)
4. Measure timeouts and cancellation with a controlled interruption or a pending read. Separate local fixture behavior from results on the named NOS. Keep credentials, raw configuration and device image artifacts out of the repository.

~~~xml
<system xmlns="urn:nokia.com:srlinux:general:system">
  <name xmlns="urn:nokia.com:srlinux:chassis:system-name">
    <host-name/>
  </name>
</system>
~~~
