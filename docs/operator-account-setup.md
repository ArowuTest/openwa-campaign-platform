# Operator sign-in and enrolment

Administrators provision a named operator and assign roles. Confirm the operator's identity before handing over a unique temporary password through an approved private channel. The invitation lasts 24 hours. Leave a new account invited. Setup activates it automatically.

The operator signs in with that password, chooses a different password of at least 20 characters, and scans the QR code with an authenticator app. A manual key is available on the same screen. The app generates the QR locally. Do not send screenshots of this screen or include setup credentials in support tickets.

Enter the six-digit code to save both changes. Until verification succeeds, the password change has not taken effect. The setup challenge expires after ten minutes or when the invitation expires, whichever comes first. Restarting sign-in replaces the QR code. If setup is interrupted, sign in with the temporary password and scan the new code. After completion, use the permanent password and the enrolled authenticator.

## Recovery

An administrator with identity administration permission must complete step-up authentication to reset credentials. Check the selected operator, record the reason, and issue a new temporary password. This is a combined reset that signs the user out and replaces the existing authenticator. It does not reinstate suspended or disabled accounts. There is no public email reset endpoint. The bootstrap account uses the deployment's existing provisioning process.

## Upgrade

Apply migration 0107 after 0106 before starting the updated API. Coordinate the API and admin web upgrade. Drain older API instances before allowing new provisioning. The older client expects an administrator-visible key and cannot complete this flow.

Legacy invitations and administrator-created accounts without a recorded successful sign-in require a fresh temporary password. Existing enrolled operators retain their credentials. Check the account history for the self-attributed setup completion and authentication events for MFA and login. Never log challenge bodies. An operator can receive a setup challenge without a session. Only the completion response sets session and CSRF cookies.
