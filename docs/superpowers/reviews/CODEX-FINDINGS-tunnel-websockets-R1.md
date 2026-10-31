1. **P1 — §4.7: owner changes leave existing sockets authorized.**  
   **Evidence, verified:** `internal/edge/fleetforward.go:69–76` refuses routes whose account no longer owns the fleet. Reload replaces the routing map (`internal/edge/edge.go:1211–1234`), but neither cancels existing upgrades nor closes channels on ownership changes. `FleetChannelAuth` reads only active box credentials (`internal/registry/fleets.go:636`); `SetDynamicAuth` closes only vanished channel names (`internal/edge/tunnel.go:319–322`).  
   **Failure scenario:** Open a socket, change the fleet owner, and reload. New requests are refused, but the old socket continues carrying traffic indefinitely. The lifecycle table and witness omit this case.  
   **Fix:** Invalidate upgrades when their captured tenancy loses eligibility, including accounts outside plan tracking. Synchronize invalidation with admission and add an owner-change witness checking both endpoints.  
   **Invariant:** An open socket cannot outlive the tenancy authority that admitted it.

2. **P2 — §§4.3, 4.7–4.8: cap reservation cleanup is incomplete.**  
   **Evidence, verified:** The cap is admitted before `RoundTripUpgrade` (`spec:330–339`), but the stated decrement happens through the upgraded body’s `Close` (`spec:486–489`). Refusals return ordinary responses untouched (`spec:366–369`), and validation or parsing errors return no upgraded body. Go’s proxy returns immediately on a transport error (`net/http/httputil/reverseproxy.go:579–585`); its upgraded-body close mechanism is installed only later (`:860–870`).  
   **Failure scenario:** Following the stated cleanup mechanism, repeated gate refusals or malformed handshakes consume the channel’s reservations until legitimate upgrades receive permanent 503s.  
   **Fix:** Specify exactly-once reservation ownership for validation errors, transport errors, ordinary refusals, malformed in-band responses and successful upgrades. Test more than 128 unsuccessful attempts followed by a successful upgrade on the same channel.  
   **Invariant:** Every reserved upgrade slot is released on every terminal path.

3. **P2 — §8.2 case 9: closing the server does not simulate hub restart.**  
   **Evidence, verified:** The proposed witness closes the hub’s server (`spec:705`). Go 1.26.10 explicitly excludes hijacked connections from both `Server.Close` and `Shutdown` (`net/http/server.go:3115–3116`, `:3162–3165`). Tunnel registration hijacks its connection (`internal/edge/tunnel.go:182`), as does the public upgrade.  
   **Failure scenario:** The listener closes while both upgraded connections remain alive; the app socket does not close as asserted.  
   **Fix:** Terminate a subprocess running the hub, or explicitly close all captured hijacked connections to model process death. Keep a separate listener-shutdown case if useful.  
   **Invariant:** The restart witness must exercise loss of established connections.

4. **P2 — §§8.1–8.2: the resource witness does not establish the stated maximum-load guarantee.**  
   **Evidence, verified:** Case 13 stalls one socket (`spec:714–716`), while the guarantee depends on 128 stalled streams retaining 32 MiB (`spec:507–513`). Also, the connection receive window cannot be read from SETTINGS alone as §8.1.6 proposes: x/net v0.60.0 advertises it through a connection-level WINDOW_UPDATE (`http2/server.go:798–801`).  
   **Failure scenario:** An undersized connection window can pass the single-socket witness while allowing enough stalled upgrades to block plain uploads.  
   **Fix:** Saturate the configured upgrade cap using scaled test windows, then complete a plain POST. Verify the production SETTINGS values and initial connection WINDOW_UPDATE separately.  
   **Invariant:** Maximum admitted upgrade traffic leaves usable stream slots and connection credit for plain requests.

5. **P2 — §10.2: the claimed TLS timing failure is unsupported by the pinned implementation.**  
   **Evidence, verified:** The hub flushes the 101 before constructing the HTTP/2 client (`internal/edge/tunnel.go:197–203`). The preface is flushed separately (`x/net/http2/transport.go:539–543`). Go 1.26.10 writes these in separate TLS records (`crypto/tls/conn.go:1254`) and reads application data from one record at a time (`:1392–1403`). TCP packet coalescing therefore does not produce the claimed TLS over-read.  
   **Failure scenario:** An unconditional “two-line” `ConnectionState` forwarding method instead risks breaking supported plaintext buffered connections: a type assertion can panic, while a zero TLS state makes x/net reject the connection (`http2/server.go:336–351`).  
   **Fix:** Correct the side finding. If retaining defensive metadata forwarding, use a TLS-specific wrapper and test buffered plaintext and TLS connections separately.  
   **Invariant:** Buffer preservation must preserve whether the underlying connection actually uses TLS.

NOT READY