| key | verdict | final text | reason |
|---|---|---|---|
| `label.bucket_read` | approve | last bucket read | |
| `acct.bucket_read_value` | approve | %s ago | |
| `acct.lease_lapsed` | revise | the gateway's lease is no longer valid: it is serving no requests; ask an operator to check bucket access and console publishing | The draft says the gateway has not read the bucket in 15 minutes, but the lease can lapse because the signed object expired even after a recent read. |
| `b.disabled_cleanup_rerun` | approve | disabled, but removing CARLOS_INFERENCE from the app's config failed: %s; the key is retired either way, so run disable again to retry the removal | |
| `status.turning_off_rerun` | approve | still turning off: the console publishes nothing here, so run carlos inference disable -app %s again to finish | |
| `status.cleanup_failed` | approve | updating the app's config failed at %s: %s | |

`recover.confirm_cmd`: append ` --console <origin>`

FLAGS: none