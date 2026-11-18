Astra round 1 on fix-dbforward-reuse-1032 at 6f2938d0: NOT READY.
(Reconstructed from the reviewing session's transcript: the original
output file was lost when the session's scratch directory was deleted.)

1. P1: the remaining-byte counter races with early-answer cleanup
   (internal/edge/edge.go ~2292). For an HA-forwarded upload larger than
   the replay limit, finishEarlyAnswer's discard read (replay.go ~186)
   overlaps the transport's pending read; both enter declaredBody.Read,
   which reads and modifies `left` outside net/http's body lock. Fix:
   serialise the whole wrapper Read; keep Close able to unblock a pending
   read; add an overlapping-read test; run the early-answer tests under
   -race.
2. P2: the synthetic EOF bypasses HTTP/2 stream completion (edge.go
   ~2278, ~2301): on HTTP/2 the declared bytes do not end the stream;
   trailers and errors come on a later read; the store door
   (storedoor.go ~293) could act before END_STREAM. Fix: restrict to
   HTTP/1, or track a real underlying EOF; add HTTP/2 tests (delayed
   END_STREAM, trailers, extra DATA).

Confirmed: the HTTP/1 root cause against Go 1.26.10's source; HTTP/1 edge
cases sound (chunked and zero length unchanged, short bodies keep
io.ErrUnexpectedEOF, CL/TE handling, 100-continue, MaxBytesReader, Close).
Census: Edge.ServeHTTP, declaredBody.Read and the internal/edge envelope
rejected pending these fixes.
