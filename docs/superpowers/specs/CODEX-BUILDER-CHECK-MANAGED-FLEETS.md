1. **What happens when a monthly box renewal fails—or the annual plan lapses while boxes remain paid?**  
   Phase 3 defines failed purchases and voluntary removal, but not these cases. The existing plans spec allows payment retries, then grace and eventual deletion. Applying that unchanged could leave unpaid machines running or disable paid capacity. The answer determines subscription coordination, shutdown deadlines and data retention.

2. **Must v1 support member-initiated recovery after a box is permanently lost?**  
   Automatic replacement is excluded, but manual recovery is unspecified. With console-assigned placement, adding a replacement box does not necessarily recover existing instances; current fleet moves are refused. The answer determines whether the plan needs safe reassignment and restoration of existing instances, beyond the explicitly discretionary draining of healthy boxes.

3. **What can a member do with the fleet’s data during the 30-day retention window after its last box goes?**  
   Can they restore the fleet by adding boxes, export the data through CARLOS, or only see the deletion date? If they restore it, does deletion stop? Keeping a bucket alone does not provide recovery through the CLI. The answer changes the removal lifecycle, recovery commands and acceptance checks.

4. **May the customer configure return routes when connecting their VPC, or must CARLOS do that through delegated access?**  
   Phase 3 limits customer setup to accepting peering and opening security groups. AWS also requires routes on both sides of the connection. The answer changes the promised onboarding flow and whether the adapter needs authority in the customer’s account. See [https://docs.aws.amazon.com/vpc/latest/peering/vpc-peering-routing.html](https://docs.aws.amazon.com/vpc/latest/peering/vpc-peering-routing.html).