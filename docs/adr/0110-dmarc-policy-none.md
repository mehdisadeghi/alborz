# ADR 110: A DMARC policy of none does not vouch for a sender

Status: accepted. Amends ADR 106.

## Context

The junk rescue (ADR 106) and domain-claimed PGP keys (`mail/pgp.go`)
trusted a From domain whose DMARC verdict passed. Most spam arrives
through correctly authenticating domains too: registering any domain,
publishing `p=none` — or none at all — and sending through a large
ESP yields `dmarc=pass` that promises nothing. RFC 7489 §6.6.1 defines
`p=none` as the Domain Owner requesting no action from the receiver.
Servers write the policy into the Authentication-Results line in a
comment (`dmarc=pass (p=NONE sp=QUARANTINE dis=NONE)`), which the
authres parser of `go-msgauth` drops per RFC 8601.

## Decision

1. `AuthResults` MUST carry the From domain's DMARC policy, read from
   the same topmost trusted field the verdict came from.
2. `Vouches` MUST report a DMARC pass as vouching unless the policy is
   stated to be none; an unstated policy fails open, so servers whose
   spelling is not recognised lose no ground.
3. The junk rescue MUST require, for its DMARC branch, a policy other
   than none (`AuthResults.Enforces`): a pass under `p=none` proves
   alignment but asks receivers for nothing, which is not enough to
   move mail on the contact's name alone. Where DMARC did not pass, the
   aligned DKIM branch of ADR 106 stands as before, whatever policy the
   domain states.
4. The domain-claimed PGP key state (`mail/pgp.go`) MUST keep using
   `Vouches`: the WKD key already came from the domain over HTTPS, and
   the pass still proves an aligned authentication of the delivery.
   A `p=none` delivery therefore does not confirm the claim.
5. The ARC set MUST NOT be read as a verdict source (ADR 106 remains):
   only a verified ARC-Seal says who wrote its results line.

## Consequences

- A contact whose domain publishes `p=none` and signs only with an
  unaligned DKIM stays in Junk.
- A signature carried by a domain-claimed key under `p=none` keeps
  `pgp.claimdomain` and is not confirmed as `pgp.claimverified`.
- Mail whose server omits the policy comment keeps the old behaviour.
- The policy regex lives beside the parser it patches; when the fork
  republishes with comment support, the regex is one deletion.

## References

- RFC 7489 §6.6.1, RFC 8601
- ADR 45, ADR 106
- `mail/authresults.go` (`AuthResults.DMARCPolicy`, `Vouches`,
  `Enforces`, `dmarcPolicy`), `mail/junkrescue.go` (`vouchedSender`),
  `mail/pgp.go` (`withDelivery`), `mail/authresults_test.go`,
  `mail/pgp_test.go`
