| key | new | why |
|---|---|---|
| `credit.pending` | pending: the gateway has not applied it yet; check again with carlos inference credit wait %s | Keeps the pending state clear and gives the operator the next step. |
| `b.price_one_of` | price set needs exactly one of -currency and -vendor | Clearly says one flag is required, and both cannot be used together. |
| `b.recover_busy` | recover could not finish while inference changes were running; nothing changed, so try again | Names the cause and confirms that nothing changed. |
| `b.recover_timeout` | recover timed out reading the bucket or the console's database; nothing changed, so try again | Identifies the reads that timed out and gives the next step. |
| `label.refused` | refused, never applied | Clearly distinguishes these credits from ones still awaiting application. |
| `acct.balance_not_listed` | unknown: the gateway has not read this account's first credit or currency yet | Covers both ways the gateway can first learn about the account. |
| `b.enable_timeout` | enable did not finish in time; carlos inference status -app %s shows whether it went through, and running enable again is safe | Explains how to check the outcome and what to do next. |
| `usage.credit_wait` | usage: carlos inference credit wait <id> | Gives the command shape directly. |

```text
  credit wait <id>
      operator: wait again for the gateway to apply a saved credit
```

To check again, run `carlos inference credit wait <id>` with the id printed on the first line of the original `credit` command.

## Flags

None.