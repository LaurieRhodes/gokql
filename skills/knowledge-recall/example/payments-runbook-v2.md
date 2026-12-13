# Payments service runbook

## Alerts

### Card authorisations failing

When the authorisation success rate falls below 94% for five minutes,
check the card network status page first. Most drops are on the
network's side and recover without action.

If the networks report no incident, look at the gateway error codes.
A burst of code 91 means the issuer is unavailable; code 05 is an
ordinary decline and does not explain a sudden drop.

### Settlement file late

The settlement file arrives from the acquirer by 02:00 UTC. If it has
not arrived by 03:00 UTC, open a ticket with the acquirer and tell the
finance on-call. Do not rerun reconciliation by hand.

## Deployments

Deploy payments changes only between 09:00 and 15:00 on weekdays.
Every deployment needs a second engineer to approve it. Deployments are
frozen from 1 December to 5 January.

## Rollback

Roll back with the previous release tag. Since release 4.2, the ledger
migration is not backward compatible: rolling back past 4.2 needs the
ledger migration reversed first, by the database on-call.
