# Payments service runbook

## Alerts

### Card authorisations failing

When the authorisation success rate falls below 92% for five minutes,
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
Every deployment needs a second engineer to approve it.

## Rollback

Roll back with the previous release tag. Database migrations in the
payments service are written to be backward compatible, so a rollback
never needs a migration to be reversed.
