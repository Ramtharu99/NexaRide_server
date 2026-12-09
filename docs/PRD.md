# NEXARIDE
# BACKEND PRODUCT REQUIREMENTS DOCUMENT (PRD)

**Project Name:** NexaRide  
**Document Type:** Backend Product Requirements Document  
**Version:** 1.0  
**Backend Language:** Go (Golang)  
**HTTP Framework:** Gin  
**Database:** PostgreSQL  
**API Architecture:** REST API  
**Initial Target Market:** Nepal  
**Currency:** NPR  
**Client Application:** Native iOS (SwiftUI)  
**Authentication:** Email/Password, Google Sign-In, Sign in with Apple  
**Push Notifications:** Firebase Cloud Messaging (FCM) with APNs  
**Payment Providers:** eSewa and Khalti  

---

# 1. PROJECT OVERVIEW

## 1.1 Introduction

NexaRide is a vehicle rental and booking platform that connects customers who need vehicles with vehicle owners and rental providers.

The backend will act as the central system responsible for authentication, user management, vehicle listings, availability, booking management, payments, notifications, reviews, and administrative operations.

The backend must be secure, scalable, maintainable, and suitable for production deployment.

## 1.2 Product Vision

Build a reliable vehicle rental platform where:

- Customers can discover and rent vehicles.
- Vehicle owners can list and manage their vehicles.
- Customers can request and manage bookings.
- Payments can be processed through supported payment providers.
- Users receive booking and payment notifications.
- Administrators can manage platform operations.

## 1.3 Primary Objectives

1. Build a production-ready Go backend.
2. Provide secure authentication using email/password, Google, and Apple.
3. Support customer, vehicle-owner, and administrator roles.
4. Provide reliable vehicle availability and booking management.
5. Integrate digital payment providers.
6. Implement push notifications.
7. Protect customer and payment-related information.
8. Provide a well-documented API for the SwiftUI application.
9. Design the system so additional clients and features can be added later.

---

# 2. USER ROLES AND PERMISSIONS

The platform will have three primary user roles.

## 2.1 Customer

Customers are users who search for and rent vehicles.

Permissions:

- Register and log in.
- Manage personal profile.
- Browse available vehicles.
- Search and filter vehicles.
- View vehicle information.
- Check availability.
- Request bookings.
- Make payments.
- Cancel eligible bookings.
- View booking history.
- Receive notifications.
- Submit reviews and ratings.
- Contact support.

## 2.2 Vehicle Owner / Provider

Providers are users who publish vehicles and manage rental requests.

Permissions:

- Register as a vehicle provider.
- Submit provider verification information.
- Create vehicle listings.
- Upload vehicle images and documents.
- Update vehicle details.
- Manage vehicle availability.
- View booking requests.
- Accept or reject booking requests.
- View rental history.
- View payment and earnings information.
- Receive booking notifications.

## 2.3 Administrator

Administrators are authorized platform operators.

Permissions:

- View dashboard statistics.
- Manage customers and providers.
- Verify or reject provider applications.
- Approve or reject vehicle listings.
- Manage vehicle categories.
- Monitor bookings.
- Monitor payments and refunds.
- Manage reported reviews.
- Suspend or activate accounts.
- Send announcements and notifications.
- View audit logs.

Administrative access must be restricted to authorized accounts. Admin privileges must never be granted through ordinary public registration.

---

# 3. TECHNOLOGY STACK

| Component | Technology |
|---|---|
| Backend language | Go |
| HTTP framework | Gin |
| Database | PostgreSQL |
| Database access | pgx / sqlc or GORM |
| Authentication | JWT + OAuth identity verification |
| Password hashing | Argon2id |
| Push notifications | Firebase Cloud Messaging |
| iOS push delivery | Apple Push Notification service |
| Image storage | AWS S3-compatible storage |
| Payment integration | eSewa and Khalti |
| API documentation | OpenAPI / Swagger |
| Logging | Structured logging |
| Database migrations | golang-migrate |
| Cache | Redis, when required |
| Deployment | Docker |
| Reverse proxy | Nginx |
| Testing | Go testing + integration tests |

**Architecture recommendation:** Start with a modular monolith rather than microservices. Keep modules independently organized so individual components can be extracted into services later if the platform grows.

---

# 4. BACKEND ARCHITECTURE

## 4.1 Architectural Requirements

The backend should follow a layered architecture:

1. API / HTTP layer.
2. Middleware layer.
3. Handler / Controller layer.
4. Service / Business logic layer.
5. Repository / Data access layer.
6. Database layer.
7. External integration layer.

Each layer should have a clearly defined responsibility.

## 4.2 Proposed Folder Structure

```text
nexaride-backend/
│
├── cmd/
│   └── api/
│       └── main.go
│
├── config/
│   └── config.go
│
├── internal/
│   ├── app/
│   │   ├── app.go
│   │   └── routes.go
│   │
│   ├── auth/
│   │   ├── handler.go
│   │   ├── service.go
│   │   ├── repository.go
│   │   ├── dto.go
│   │   └── token.go
│   │
│   ├── users/
│   ├── providers/
│   ├── vehicles/
│   ├── categories/
│   ├── bookings/
│   ├── availability/
│   ├── payments/
│   ├── refunds/
│   ├── notifications/
│   ├── reviews/
│   ├── favorites/
│   ├── uploads/
│   ├── support/
│   ├── admin/
│   └── audit/
│
├── pkg/
│   ├── database/
│   ├── logger/
│   ├── validator/
│   ├── response/
│   ├── errors/
│   ├── middleware/
│   ├── storage/
│   └── security/
│
├── migrations/
│
├── docs/
│   └── openapi.yaml
│
├── tests/
│   ├── integration/
│   └── fixtures/
│
├── scripts/
│
├── Dockerfile
├── docker-compose.yml
├── Makefile
├── go.mod
├── go.sum
├── .env.example
└── README.md
```

Each business module should contain its own handlers, services, repositories, models, and request/response DTOs where appropriate.

---

# 5. AUTHENTICATION AND AUTHORIZATION

Authentication is one of the most important backend modules.

## 5.1 Supported Authentication Methods

The system must support:

- Email and password registration.
- Email and password login.
- Google Sign-In.
- Sign in with Apple.
- Access-token authentication.
- Refresh-token session renewal.
- Logout.
- Logout from all devices.
- Password reset.
- Email verification.

Phone-number OTP authentication can be added as a future enhancement.

## 5.2 Email Registration

Required fields:

- Full name.
- Email address.
- Password.
- Confirm password.
- Accepted terms and conditions.

Backend requirements:

1. Validate all incoming fields.
2. Normalize email addresses.
3. Check whether the email already exists.
4. Validate password strength.
5. Hash the password using Argon2id.
6. Create the user account.
7. Send email verification.
8. Return an appropriate registration response.

An unverified email account should have restricted access until verification is completed.

## 5.3 Email Login

The login process must:

1. Validate email and password.
2. Find the account.
3. Verify the password hash.
4. Check account status.
5. Generate access and refresh tokens.
6. Record the login session.
7. Return authenticated user information.

The backend must not disclose whether a particular email address exists when authentication fails.

## 5.4 Google Authentication

Requirements:

- Accept Google identity credentials from the client.
- Verify the identity token on the backend.
- Validate issuer, audience, expiry, and signature.
- Retrieve the verified provider subject identifier.
- Find or create the corresponding user.
- Link the Google identity to the user account.
- Issue NexaRide access and refresh tokens.

Never trust a user ID, email, or authentication status supplied by the client without verifying the identity token.

## 5.5 Apple Authentication

Requirements:

- Accept Apple's identity token.
- Verify the token using Apple's public keys.
- Validate issuer, audience, expiry, and signature.
- Identify the user using Apple's stable subject identifier.
- Support Apple's private relay email addresses.
- Handle first-time authorization information correctly.
- Link the Apple identity to the user's account.
- Issue NexaRide tokens.

The system must not require the user's normal email address if Apple provides a private relay address.

## 5.6 Token Management

Recommended configuration:

| Token | Purpose | Suggested lifetime |
|---|---|---|
| Access token | API authentication | 15 minutes |
| Refresh token | Renew access token | 30 days |

Requirements:

- Access tokens should be short-lived.
- Refresh tokens should rotate after successful use.
- Store refresh-token hashes in the database.
- Detect reuse of revoked refresh tokens.
- Support device/session management.
- Allow users to revoke individual sessions.
- Allow global logout.
- Never store raw refresh tokens in plaintext.

## 5.7 Authorization

Implement role-based access control (RBAC).

| API operation | Customer | Provider | Admin |
|---|---|---|---|
| Browse vehicles | Yes | Yes | Yes |
| Create booking | Yes | No | Yes, if authorized |
| Add vehicle | No | Yes | Yes |
| Manage own vehicles | No | Yes | Yes |
| Approve listings | No | No | Yes |
| Manage users | No | No | Yes |
| View own bookings | Yes | Yes | Yes |

Every protected operation must also enforce resource ownership. For example, a provider must not be able to edit another provider's vehicle by changing the vehicle ID in the API request.

---

# 6. USER MANAGEMENT MODULE

## 6.1 User Profile

The backend must store:

- User ID.
- Full name.
- Email.
- Phone number.
- Profile image.
- Account status.
- Email verification status.
- Authentication provider.
- Created date.
- Updated date.

Sensitive authentication data must be separated from public profile information.

## 6.2 Profile Operations

Users should be able to:

- View their profile.
- Update their name.
- Update their phone number.
- Upload a profile image.
- Change their password.
- View account information.
- Request account deletion.

## 6.3 Account Status

Possible account statuses:

- Active.
- Pending verification.
- Suspended.
- Deactivated.
- Deletion requested.

The backend must prevent suspended accounts from performing restricted operations.

---

# 7. VEHICLE PROVIDER MODULE

## 7.1 Provider Registration

A user should be able to apply to become a vehicle provider.

Required information may include:

- Full name or business name.
- Contact number.
- Email.
- Address.
- Identity verification documents.
- Business registration documents, where applicable.

## 7.2 Provider Verification

Provider statuses:

- Pending.
- Under review.
- Approved.
- Rejected.
- Suspended.

Only approved providers can publish active vehicle listings.

## 7.3 Provider Dashboard Data

The backend should provide:

- Total vehicles.
- Active listings.
- Pending booking requests.
- Confirmed bookings.
- Completed rentals.
- Cancelled bookings.
- Total earnings.
- Recent booking activity.

Earnings must be calculated using verified payment and settlement records, not client-side calculations.

---

# 8. VEHICLE MANAGEMENT MODULE

## 8.1 Vehicle Categories

Initial categories should include:

- Cars.
- Motorcycles.
- Scooters.
- SUVs.
- Vans.
- Jeeps.

Administrators should be able to add or remove categories without requiring a backend deployment.

## 8.2 Vehicle Information

Each vehicle should support:

- Vehicle ID.
- Provider ID.
- Vehicle name.
- Brand.
- Model.
- Manufacturing year.
- Registration number.
- Category.
- Fuel type.
- Transmission type.
- Seating capacity.
- Rental price.
- Description.
- Location.
- Latitude and longitude.
- Main image.
- Additional images.
- Vehicle documents.
- Listing status.
- Created date.

## 8.3 Vehicle Listing Operations

Providers should be able to:

- Create a vehicle.
- Update vehicle information.
- Upload vehicle images.
- Upload required documents.
- Submit listing for approval.
- Temporarily deactivate a listing.
- Reactivate an eligible listing.
- Delete a listing when there are no conflicting bookings.

## 8.4 Vehicle Approval

Vehicle statuses:

- Draft.
- Pending approval.
- Approved.
- Rejected.
- Suspended.
- Inactive.

The system should store rejection reasons and administrator actions.

---

# 9. VEHICLE SEARCH AND DISCOVERY

Customers must be able to search vehicles based on their requirements.

## 9.1 Search Filters

Supported filters:

- Vehicle category.
- Location.
- Pickup date.
- Return date.
- Minimum price.
- Maximum price.
- Fuel type.
- Transmission.
- Seating capacity.
- Vehicle rating.
- Availability.

## 9.2 Sorting

The backend should support:

- Lowest price.
- Highest price.
- Highest rating.
- Most recently added.
- Most popular.

## 9.3 Search Requirements

- Search results must include only eligible published listings.
- Availability must be checked against booking records.
- Pagination is required.
- Filtering and sorting should happen server-side.
- Search must return consistent results.
- Database indexes should support frequently used filters.

---

# 10. VEHICLE AVAILABILITY MODULE

The availability module prevents overlapping bookings.

## 10.1 Requirements

Providers must be able to:

- Set available dates.
- Block unavailable dates.
- Update availability.
- View booked periods.

Customers must be able to:

- Check availability.
- Select rental start and end dates.
- Receive an availability response before submitting a booking.

## 10.2 Availability Rules

The backend must:

1. Validate rental dates.
2. Reject past pickup dates.
3. Reject invalid date ranges.
4. Check existing confirmed bookings.
5. Check pending bookings with active reservation holds.
6. Check provider-blocked dates.
7. Prevent overlapping reservations.

**Important:** Availability checks and booking creation must use database transactions and appropriate concurrency protection. Two customers must not be able to reserve the same vehicle for overlapping periods because they submitted requests at nearly the same time.

A reservation hold should have an expiry time so unpaid or abandoned booking attempts do not block availability indefinitely.

---

# 11. BOOKING MANAGEMENT MODULE

Booking is a core business module.

## 11.1 Booking Information

Each booking should contain:

- Booking ID.
- Customer ID.
- Provider ID.
- Vehicle ID.
- Pickup date and time.
- Return date and time.
- Pickup location.
- Return location, if different.
- Rental duration.
- Rental price.
- Additional fees.
- Discount amount.
- Tax, if applicable.
- Total amount.
- Payment status.
- Booking status.
- Created date.

## 11.2 Booking Workflow

1. Customer selects a vehicle.
2. Customer selects pickup and return dates.
3. Backend checks vehicle availability.
4. Backend calculates the price and creates a booking request.
5. Provider accepts or rejects the request, if approval is required.
6. Customer completes the required payment.
7. Backend confirms the booking after all required conditions are met.
8. Booking becomes active when the rental starts.
9. Booking is marked completed after the rental period and the required confirmation process.

## 11.3 Booking Statuses

| Status | Description |
|---|---|
| Pending | Waiting for provider decision |
| Accepted | Provider accepted the request |
| Rejected | Provider rejected the request |
| Awaiting payment | Payment is required |
| Confirmed | Booking is fully confirmed |
| Active | Rental has started |
| Completed | Rental finished |
| Cancelled | Booking cancelled |
| Expired | Booking or payment hold expired |

The backend must enforce valid status transitions. The client must not be allowed to change booking status directly.

## 11.4 Booking Rules

- A customer cannot book an unavailable vehicle.
- A provider cannot approve their own customer booking.
- A provider can only manage their own bookings.
- A confirmed booking cannot be silently deleted.
- Cancellation must follow the platform's cancellation policy.
- Payment and refund records must remain auditable.
- Booking price must be calculated and stored server-side.
- Booking status changes must be recorded.

---

# 12. PRICING AND RENTAL CALCULATION

The backend must calculate rental prices rather than trusting totals sent by the iOS app.

## 12.1 Pricing Components

A rental quotation may contain:

- Base rental price.
- Rental duration.
- Additional driver fees, if supported.
- Delivery or pickup charges.
- Optional insurance charges.
- Discounts.
- Applicable taxes.
- Platform service fee.

## 12.2 Example Calculation

Daily rental price: NPR 3,000  
Rental duration: 3 days  
Base rental amount: NPR 9,000  
Additional charges: NPR 500  
Discount: NPR 500  

**Estimated Total: NPR 9,000**

This is an illustrative calculation only. Actual fees and taxes depend on the business policy.

The backend must store the quotation details associated with a booking so historical prices do not change when a provider updates their rental price.

---

# 13. PAYMENT INTEGRATION MODULE

The initial release should support digital payments commonly used in Nepal.

## 13.1 Supported Providers

- eSewa.
- Khalti.

Additional payment methods can be introduced later.

## 13.2 Payment Requirements

- Create payment request.
- Generate unique payment reference.
- Initiate payment with the selected provider.
- Verify payment on the backend.
- Handle payment success.
- Handle payment failure.
- Handle cancelled payments.
- Handle delayed callbacks.
- Prevent duplicate payment processing.
- Store payment transaction records.
- Support refund requests.

## 13.3 Payment Workflow

1. Customer submits booking request.
2. Backend validates booking and pricing.
3. Backend creates a payment record.
4. Backend generates the payment initiation request.
5. Customer completes payment using the provider.
6. Payment provider sends a callback or the client requests verification.
7. Backend independently verifies the transaction with the payment provider.
8. Backend updates payment status.
9. Backend confirms the booking when required conditions are met.
10. Backend sends confirmation notifications.

## 13.4 Payment Statuses

- Initiated.
- Pending.
- Successful.
- Failed.
- Cancelled.
- Refunded.
- Partially refunded.

## 13.5 Payment Security

- Never trust client-provided payment success.
- Verify transactions server-side.
- Validate signatures or provider verification responses.
- Use idempotency to prevent duplicate processing.
- Store provider transaction references.
- Do not store card details.
- Protect payment callback endpoints.
- Keep payment audit logs.

## 13.6 Refund Management

Administrators should be able to review and approve eligible refunds.

Refund requirements:

- Refund request creation.
- Refund reason.
- Refund amount.
- Provider transaction reference.
- Refund status.
- Refund history.

Refunds must be processed according to the payment provider's supported API and the platform's cancellation policy.

---

# 14. PUSH NOTIFICATION MODULE

The backend must provide push notifications using Firebase Cloud Messaging (FCM).

For iOS, Firebase must be configured with Apple Push Notification service (APNs).

## 14.1 Notification Events

| Event | Recipient |
|---|---|
| Registration successful | Customer |
| Email verified | Customer |
| Booking request created | Provider |
| Booking accepted | Customer |
| Booking rejected | Customer |
| Payment successful | Customer |
| Payment failed | Customer |
| Booking cancelled | Customer and provider |
| Rental reminder | Customer |
| New review received | Provider |
| Provider verification approved | Provider |
| Provider verification rejected | Provider |
| Platform announcement | Selected users |

## 14.2 Notification Requirements

- Register device tokens.
- Support multiple devices per user.
- Update expired or changed tokens.
- Remove invalid tokens.
- Send targeted notifications.
- Send topic-based announcements where appropriate.
- Store notification history.
- Support read/unread status.
- Track delivery attempts where available.
- Retry temporary failures safely.

## 14.3 Notification Data

Each notification should contain:

- Notification ID.
- User ID.
- Title.
- Message.
- Notification type.
- Related entity ID.
- Read status.
- Created date.

Notifications should deep-link users to the appropriate booking, vehicle, or payment screen in the iOS application.

---

# 15. IMAGE AND DOCUMENT UPLOAD MODULE

The backend should use object storage rather than storing large image files directly in PostgreSQL.

## 15.1 Upload Types

- Profile images.
- Vehicle images.
- Vehicle registration documents.
- Provider identity documents.
- Provider business documents.
- Support attachments.

## 15.2 Requirements

- Validate file type.
- Validate file size.
- Generate unique storage keys.
- Restrict unauthorized document access.
- Support multiple vehicle images.
- Support image deletion.
- Store file metadata.
- Use signed URLs for private files.
- Scan or otherwise inspect uploaded files before allowing sensitive documents to be used.

Private identity and registration documents must not be publicly accessible.

---

# 16. REVIEWS AND RATINGS MODULE

Customers should be able to review vehicles and rental experiences.

## 16.1 Review Information

- Review ID.
- Customer ID.
- Vehicle ID.
- Booking ID.
- Rating.
- Review text.
- Created date.
- Updated date.

## 16.2 Rules

- Only customers with eligible completed bookings can review a vehicle.
- One review per booking.
- Ratings must be within the defined range, such as 1–5.
- Customers can edit or delete reviews according to platform policy.
- Administrators can hide inappropriate reviews.
- Average vehicle ratings should be recalculated or maintained consistently.

---

# 17. FAVORITES MODULE

Customers should be able to save vehicles for later.

Requirements:

- Add vehicle to favorites.
- Remove vehicle from favorites.
- List favorite vehicles.
- Prevent duplicate favorites.
- Ensure users can only access their own favorites.

---

# 18. SUPPORT AND CONTACT MODULE

The backend should support customer assistance.

Features:

- Create support request.
- Select support category.
- Add subject and description.
- Attach images or documents.
- View support request status.
- Add replies.
- Close support requests.
- Allow administrators to manage support tickets.

Suggested support statuses:

- Open.
- In progress.
- Waiting for customer.
- Resolved.
- Closed.

---

# 19. ADMIN MANAGEMENT MODULE

An administrator must be able to control the platform through protected backend operations.

## 19.1 Dashboard

Dashboard data:

- Total customers.
- Total providers.
- Total vehicles.
- Pending vehicle approvals.
- Pending provider verifications.
- Total bookings.
- Active bookings.
- Completed bookings.
- Cancelled bookings.
- Payment volume.
- Refund volume.

## 19.2 User Management

- List users.
- Search users.
- View user details.
- Suspend accounts.
- Reactivate accounts.
- Review account activity.

## 19.3 Vehicle Management

- View listings.
- Approve listings.
- Reject listings.
- Suspend listings.
- Manage categories.

## 19.4 Booking Management

- View all bookings.
- Search bookings.
- Review booking details.
- Investigate disputes.
- View cancellation information.

## 19.5 Payment Management

- View transactions.
- Search payment references.
- Review failed transactions.
- Manage eligible refunds.
- Export financial reports.

## 19.6 Audit Logging

Important administrative actions must be recorded:

- Administrator ID.
- Action type.
- Target entity.
- Previous state.
- New state.
- Timestamp.
- Request metadata where appropriate.

---

# 20. API DESIGN REQUIREMENTS

## 20.1 API Standards

Base API URL:

```text
https://api.nexaride.com/api/v1
```

Requirements:

- RESTful API conventions.
- JSON request and response bodies.
- HTTPS only in production.
- Consistent response structure.
- Standard HTTP status codes.
- Pagination for collection endpoints.
- Request validation.
- API versioning.
- Rate limiting.
- OpenAPI documentation.

## 20.2 Standard Success Response

```json
{
  "success": true,
  "message": "Request completed successfully",
  "data": {
    "id": "resource-id"
  }
}
```

## 20.3 Standard Error Response

```json
{
  "success": false,
  "message": "Validation failed",
  "errors": {
    "email": [
      "A valid email address is required"
    ]
  }
}
```

## 20.4 HTTP Status Codes

| Status | Usage |
|---|---|
| 200 | Successful request |
| 201 | Resource created |
| 204 | Successful request with no response body |
| 400 | Invalid request |
| 401 | Unauthenticated |
| 403 | Unauthorized |
| 404 | Resource not found |
| 409 | Conflict |
| 422 | Validation error |
| 429 | Too many requests |
| 500 | Internal server error |
| 503 | Service unavailable |

---

# 21. PROPOSED API ENDPOINTS

The following endpoints represent the initial API contract. Exact request and response schemas should be defined in the OpenAPI specification.

## 21.1 Authentication

| Method | Endpoint | Purpose |
|---|---|---|
| POST | `/auth/register` | Register with email |
| POST | `/auth/login` | Email login |
| POST | `/auth/google` | Google authentication |
| POST | `/auth/apple` | Apple authentication |
| POST | `/auth/refresh` | Refresh access token |
| POST | `/auth/logout` | Logout current session |
| POST | `/auth/logout-all` | Logout all sessions |
| POST | `/auth/forgot-password` | Request password reset |
| POST | `/auth/reset-password` | Reset password |
| POST | `/auth/verify-email` | Verify email |
| POST | `/auth/resend-verification` | Resend verification |

## 21.2 User Profile

| Method | Endpoint | Purpose |
|---|---|---|
| GET | `/users/me` | Get current profile |
| PATCH | `/users/me` | Update profile |
| POST | `/users/me/avatar` | Upload profile image |
| PATCH | `/users/me/password` | Change password |
| DELETE | `/users/me` | Request account deletion |
| GET | `/users/me/sessions` | List active sessions |
| DELETE | `/users/me/sessions/{id}` | Revoke session |

## 21.3 Providers

| Method | Endpoint | Purpose |
|---|---|---|
| POST | `/providers/apply` | Apply as provider |
| GET | `/providers/me` | Get provider profile |
| PATCH | `/providers/me` | Update provider details |
| GET | `/providers/me/dashboard` | Provider dashboard |
| GET | `/providers/me/verification` | Get verification status |

## 21.4 Vehicles

| Method | Endpoint | Purpose |
|---|---|---|
| GET | `/vehicles` | Browse vehicles |
| GET | `/vehicles/{id}` | Get vehicle details |
| POST | `/vehicles` | Create vehicle listing |
| PATCH | `/vehicles/{id}` | Update vehicle |
| DELETE | `/vehicles/{id}` | Delete eligible listing |
| POST | `/vehicles/{id}/images` | Upload vehicle images |
| GET | `/providers/me/vehicles` | List provider vehicles |
| POST | `/vehicles/{id}/submit` | Submit for approval |

## 21.5 Categories

| Method | Endpoint | Purpose |
|---|---|---|
| GET | `/categories` | List categories |
| GET | `/categories/{id}` | Category details |

## 21.6 Availability

| Method | Endpoint | Purpose |
|---|---|---|
| GET | `/vehicles/{id}/availability` | Check availability |
| GET | `/providers/me/availability` | Get provider availability |
| POST | `/vehicles/{id}/availability` | Update availability |
| POST | `/vehicles/{id}/blocked-dates` | Block dates |
| DELETE | `/vehicles/{id}/blocked-dates/{id}` | Remove blocked dates |

## 21.7 Bookings

| Method | Endpoint | Purpose |
|---|---|---|
| POST | `/bookings/quote` | Calculate rental quotation |
| POST | `/bookings` | Create booking request |
| GET | `/bookings` | List customer bookings |
| GET | `/bookings/{id}` | Booking details |
| POST | `/bookings/{id}/accept` | Provider accepts |
| POST | `/bookings/{id}/reject` | Provider rejects |
| POST | `/bookings/{id}/cancel` | Cancel booking |
| POST | `/bookings/{id}/start` | Start rental |
| POST | `/bookings/{id}/complete` | Complete rental |
| GET | `/providers/me/bookings` | Provider booking list |

## 21.8 Payments

| Method | Endpoint | Purpose |
|---|---|---|
| POST | `/payments/initiate` | Initiate payment |
| GET | `/payments/{id}` | Payment details |
| POST | `/payments/verify` | Verify payment |
| POST | `/payments/webhooks/esewa` | eSewa callback |
| POST | `/payments/webhooks/khalti` | Khalti callback |
| GET | `/payments/history` | Payment history |
| POST | `/payments/{id}/refund-request` | Request refund |

Webhook paths and verification methods must follow the official payment provider integration requirements.

## 21.9 Notifications

| Method | Endpoint | Purpose |
|---|---|---|
| POST | `/devices/register` | Register device token |
| DELETE | `/devices/{id}` | Remove device |
| GET | `/notifications` | Notification list |
| PATCH | `/notifications/{id}/read` | Mark as read |
| POST | `/notifications/read-all` | Mark all as read |

## 21.10 Reviews and Favorites

| Method | Endpoint | Purpose |
|---|---|---|
| POST | `/reviews` | Create review |
| GET | `/vehicles/{id}/reviews` | Vehicle reviews |
| PATCH | `/reviews/{id}` | Update review |
| DELETE | `/reviews/{id}` | Delete review |
| GET | `/favorites` | List favorites |
| POST | `/favorites/{vehicleId}` | Add favorite |
| DELETE | `/favorites/{vehicleId}` | Remove favorite |

## 21.11 Support

| Method | Endpoint | Purpose |
|---|---|---|
| POST | `/support/tickets` | Create ticket |
| GET | `/support/tickets` | List tickets |
| GET | `/support/tickets/{id}` | Ticket details |
| POST | `/support/tickets/{id}/messages` | Add reply |

## 21.12 Administration

All admin endpoints must require administrator authorization.

| Method | Endpoint | Purpose |
|---|---|---|
| GET | `/admin/dashboard` | Admin dashboard |
| GET | `/admin/users` | Manage users |
| PATCH | `/admin/users/{id}/status` | Change account status |
| GET | `/admin/providers` | Manage providers |
| POST | `/admin/providers/{id}/approve` | Approve provider |
| POST | `/admin/providers/{id}/reject` | Reject provider |
| GET | `/admin/vehicles/pending` | Pending vehicle listings |
| POST | `/admin/vehicles/{id}/approve` | Approve vehicle |
| POST | `/admin/vehicles/{id}/reject` | Reject vehicle |
| GET | `/admin/bookings` | Manage bookings |
| GET | `/admin/payments` | Manage payments |
| GET | `/admin/refunds` | Manage refunds |
| GET | `/admin/audit-logs` | View audit history |

---

# 22. DATABASE REQUIREMENTS

PostgreSQL will be the primary relational database.

## 22.1 Main Database Tables

| Table | Purpose |
|---|---|
| `users` | Customer and provider account information |
| `user_identities` | Google, Apple, and other login identities |
| `user_sessions` | Refresh-token sessions |
| `email_verifications` | Email verification records |
| `password_resets` | Password reset records |
| `provider_profiles` | Provider-specific information |
| `provider_documents` | Provider verification documents |
| `vehicle_categories` | Vehicle categories |
| `vehicles` | Vehicle information |
| `vehicle_images` | Vehicle image metadata |
| `vehicle_documents` | Vehicle document metadata |
| `vehicle_availability` | Availability information |
| `vehicle_blocked_dates` | Provider-blocked dates |
| `bookings` | Rental bookings |
| `booking_status_history` | Booking status changes |
| `booking_quotes` | Pricing quotation snapshots |
| `payments` | Payment transactions |
| `payment_events` | Payment callback and verification history |
| `refunds` | Refund requests and results |
| `notifications` | Notification history |
| `device_tokens` | Push notification devices |
| `reviews` | Customer ratings and reviews |
| `favorites` | Saved vehicles |
| `support_tickets` | Support requests |
| `support_messages` | Support conversations |
| `admin_roles` | Admin authorization |
| `audit_logs` | Sensitive action history |

## 22.2 Database Requirements

- Use UUID or another consistent unique identifier strategy.
- Add foreign key constraints.
- Add indexes for frequently queried columns.
- Use transactions for critical operations.
- Add created and updated timestamps.
- Use soft deletion where appropriate.
- Avoid storing unnecessary sensitive information.
- Define retention policies for personal and payment-related data.
- Use database migrations for all schema changes.

## 22.3 Important Indexes

Examples:

- `users.email`
- `vehicles.provider_id`
- `vehicles.category_id`
- `vehicles.status`
- `bookings.customer_id`
- `bookings.provider_id`
- `bookings.vehicle_id`
- `bookings.status`
- `payments.booking_id`
- `notifications.user_id`

Availability queries must be optimized as booking volume increases.

---

# 23. VALIDATION REQUIREMENTS

All validation must happen on the backend, even when the iOS application performs client-side validation.

## 23.1 Authentication Validation

- Valid email format.
- Password strength.
- Required fields.
- Duplicate email checks.
- Valid OAuth tokens.
- Expired token rejection.
- Account status verification.

## 23.2 Vehicle Validation

- Valid category.
- Valid rental price.
- Valid manufacturing year.
- Required vehicle details.
- Allowed image formats.
- Maximum upload size.
- Valid provider ownership.

## 23.3 Booking Validation

- Valid vehicle ID.
- Valid pickup and return dates.
- Pickup before return.
- Availability check.
- Valid customer.
- Valid booking state.
- Server-side price calculation.

## 23.4 Payment Validation

- Valid booking reference.
- Valid transaction reference.
- Payment amount matches the expected amount.
- Provider verification succeeds.
- Duplicate transaction protection.
- Valid payment state transition.

## 23.5 General Validation

- Reject unexpected fields where appropriate.
- Sanitize text inputs.
- Prevent SQL injection through parameterized queries.
- Limit request payload sizes.
- Validate file uploads.
- Normalize and validate location data.

---

# 24. SECURITY REQUIREMENTS

Security must be implemented from the beginning.

## 24.1 Authentication Security

- Argon2id password hashing.
- Short-lived access tokens.
- Refresh-token rotation.
- Secure token storage on the client.
- Revocable sessions.
- OAuth token verification.
- Brute-force protection.

## 24.2 API Security

- HTTPS only.
- Authentication middleware.
- Role-based authorization.
- Resource ownership checks.
- Rate limiting.
- Request validation.
- CORS restrictions.
- Secure headers.
- Consistent error handling.

## 24.3 Database Security

- Parameterized queries.
- Least-privilege database user.
- Encrypted backups.
- Database access restrictions.
- Secure secret management.
- Regular backup verification.

## 24.4 Payment Security

- Server-side verification.
- Signed callback verification where supported.
- Idempotency.
- Transaction audit history.
- No client-controlled payment status.

## 24.5 Privacy

- Do not log passwords or tokens.
- Do not expose private provider documents.
- Restrict access to identity information.
- Provide account deletion workflows.
- Define retention and deletion rules.
- Avoid unnecessary collection of personal data.

---

# 25. NON-FUNCTIONAL REQUIREMENTS

## 25.1 Performance

- Common API requests should target a response time under 500 ms under normal load, excluding external provider latency.
- Vehicle search should support pagination.
- Database queries must be optimized.
- Image delivery should use object storage and a CDN where appropriate.
- Slow external operations should not block unrelated requests.

## 25.2 Scalability

- Support increasing numbers of users.
- Support increasing vehicle listings.
- Support concurrent booking requests.
- Allow horizontal API scaling.
- Use Redis for caching or coordination when justified.
- Keep modules independently maintainable.

## 25.3 Reliability

- Graceful error handling.
- Database backup strategy.
- Recovery procedures.
- Retry mechanisms for temporary external failures.
- Idempotent payment and notification operations.
- Health checks.

## 25.4 Maintainability

- Consistent naming conventions.
- Modular code structure.
- Unit tests.
- Integration tests.
- API documentation.
- Database migrations.
- Structured logs.
- Environment-specific configuration.

---

# 26. BACKGROUND JOBS AND SCHEDULED TASKS

The backend must support asynchronous tasks.

Required jobs:

- Email verification delivery.
- Password reset emails.
- Booking reminders.
- Expired reservation cleanup.
- Expired payment cleanup.
- Notification retries.
- Provider verification reminders.
- Scheduled announcements.
- Payment reconciliation.
- Refund status reconciliation.

Jobs should be retryable and idempotent. A temporary notification or email failure must not create duplicate bookings or payments.

---

# 27. LOGGING AND MONITORING

## 27.1 Logging

Log:

- API request metadata.
- Error details.
- Authentication events.
- Booking status changes.
- Payment events.
- Administrative actions.
- Background job execution.

Never log passwords, raw access tokens, refresh tokens, or sensitive identity documents.

## 27.2 Monitoring

Monitor:

- API uptime.
- API response times.
- Error rates.
- Database connection health.
- Database query performance.
- Payment verification failures.
- Notification failures.
- Background job failures.
- Storage availability.

## 27.3 Health Endpoints

```text
GET /health
GET /ready
```

The health endpoint should report process health. The readiness endpoint should check required dependencies, such as database connectivity.

---

# 28. TESTING REQUIREMENTS

## 28.1 Unit Testing

Test:

- Authentication services.
- Token generation.
- Password validation.
- Vehicle validation.
- Pricing calculations.
- Booking state transitions.
- Availability logic.
- Payment state transitions.
- Permission checks.

## 28.2 Integration Testing

Test:

- PostgreSQL operations.
- Registration and login.
- Google and Apple identity verification.
- Vehicle creation.
- Booking creation.
- Concurrent booking attempts.
- Payment verification.
- Notification registration.
- Admin permissions.

## 28.3 Security Testing

Test:

- Unauthorized API access.
- Cross-user resource access.
- Invalid JWT tokens.
- Expired refresh tokens.
- Refresh-token reuse.
- SQL injection attempts.
- Excessive API requests.
- Payment callback manipulation.
- Duplicate payment processing.

## 28.4 Acceptance Testing

The backend must pass end-to-end tests covering the primary customer and provider journeys before production release.

---

# 29. DEPLOYMENT AND INFRASTRUCTURE

## 29.1 Environments

Maintain separate environments:

- Development.
- Staging.
- Production.

Each environment must use separate configuration and credentials.

## 29.2 Production Requirements

- Linux server or managed container platform.
- Dockerized Go API.
- PostgreSQL database.
- HTTPS through reverse proxy or load balancer.
- Object storage.
- Secure secrets.
- Automated database backups.
- Centralized logs.
- Monitoring and alerting.

## 29.3 CI/CD

The deployment pipeline should:

1. Check out source code.
2. Install Go dependencies.
3. Run formatting checks.
4. Run static analysis.
5. Run unit tests.
6. Run integration tests.
7. Build the application.
8. Build the Docker image.
9. Deploy to staging.
10. Run health checks.
11. Deploy to production after approval.

Database migrations must be managed carefully to avoid breaking older application versions during deployment.

---

# 30. DEVELOPMENT PHASES

## Phase 1 – Foundation

- Go project setup.
- PostgreSQL integration.
- Configuration management.
- Logging and error handling.
- API versioning.
- Database migrations.

## Phase 2 – Authentication

- Email/password authentication.
- Google authentication.
- Apple authentication.
- JWT and refresh-token sessions.
- User profiles.
- Role-based authorization.

## Phase 3 – Vehicle Management

- Provider registration.
- Provider verification.
- Vehicle categories.
- Vehicle listings.
- Image and document uploads.
- Vehicle approval.

## Phase 4 – Booking System

- Vehicle search.
- Availability management.
- Pricing engine.
- Booking requests.
- Provider acceptance and rejection.
- Booking status management.

## Phase 5 – Payments and Notifications

- eSewa integration.
- Khalti integration.
- Payment verification.
- Refund workflow.
- FCM and APNs.
- Notification history.

## Phase 6 – Additional Features

- Reviews and ratings.
- Favorites.
- Support tickets.
- Booking reminders.
- Provider earnings.

## Phase 7 – Admin and Production

- Admin endpoints.
- Audit logging.
- Security testing.
- Performance testing.
- CI/CD.
- Production deployment.

---

# 31. BACKEND ACCEPTANCE CRITERIA

The backend is considered ready for its first production release when:

- [ ] Customers can register and log in securely.
- [ ] Google authentication works with server-side token verification.
- [ ] Apple authentication works with server-side token verification.
- [ ] Access and refresh-token rotation work correctly.
- [ ] Users can manage their profiles.
- [ ] Providers can apply and complete verification.
- [ ] Approved providers can create vehicle listings.
- [ ] Administrators can approve vehicle listings.
- [ ] Customers can search and filter vehicles.
- [ ] Vehicle availability is checked correctly.
- [ ] Concurrent requests cannot create overlapping confirmed reservations.
- [ ] Booking requests follow valid state transitions.
- [ ] Rental prices are calculated on the backend.
- [ ] eSewa and Khalti payments can be verified server-side.
- [ ] Duplicate payment processing is prevented.
- [ ] FCM push notifications are delivered to registered devices.
- [ ] Customers can view booking history.
- [ ] Providers can manage their bookings.
- [ ] Administrators can manage the platform.
- [ ] Sensitive operations are recorded in audit logs.
- [ ] API documentation is available.
- [ ] Automated tests pass.
- [ ] Production deployment and backup procedures are tested.

---

# 32. IMPORTANT BUSINESS DECISIONS BEFORE DEVELOPMENT

The following decisions must be finalized because they directly affect the database design, API behavior, and booking/payment workflows.

| Decision | Recommended initial approach |
|---|---|
| Booking approval | Provider approval required |
| Payment timing | Pay after provider accepts |
| Payment type | Full payment initially |
| Rental categories | Cars, motorcycles, scooters, SUVs |
| Provider app | Same app with provider role initially |
| Guest browsing | Allow browsing without login |
| Booking creation | Require authenticated customer |
| Vehicle approval | Admin approval required |
| Provider verification | Manual admin verification |
| Refunds | Admin-reviewed initially |
| Rental duration | Hourly or daily pricing to be finalized |
| Language | English initially, Nepali later |
| Currency | NPR |
| Location | Nepal initially |

These are proposed defaults, not finalized business policies. Cancellation fees, refundable deposits, insurance, vehicle handover, damage claims, and provider settlements need explicit business rules before implementation.

---

# 33. FUTURE ENHANCEMENTS

The architecture should leave room for:

- Real-time vehicle tracking.
- Map-based vehicle discovery.
- In-app customer/provider chat.
- Driver services.
- Vehicle delivery.
- Coupon and promotion systems.
- Subscription plans for providers.
- Loyalty and reward points.
- Dynamic pricing.
- Automated provider payouts.
- Advanced analytics.
- Multi-country support.
- Android application support.

These features should not delay the first release unless they are essential to the business model.

---

# 34. FINAL PROJECT DEFINITION

NexaRide's backend will be the central source of truth for the entire platform.

The Go API must control authentication, authorization, vehicle listings, availability, booking states, pricing, payments, notifications, and administrative operations.

The SwiftUI application should communicate with the backend through the documented versioned REST API. It must never be responsible for making authoritative decisions about payment success, booking confirmation, pricing, or user permissions.

**Recommended first development milestone:** Complete the foundation, authentication, user management, provider management, vehicle management, and booking modules before starting payment integrations.

---

**END OF DOCUMENT**

**NexaRide – Backend Product Requirements Document**  
**Version 1.0**