| key | new text | why |
|---|---|---|
| `lost_edges_published` | The member's edges record `{key}` is still published. Do not delete it by hand. Termination recovery on the remaining boxes retires it. Drains on the other members do not wait for the member once a box has recorded its departure. | Adds the required instruction that the boxes remove the record, not the operator. |

FLAGS: none