package authapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The paths of MFA (LATER-05).
const (
	// MFAPath is the path of the sign-in's second step.
	MFAPath = api.BasePath + "/auth/mfa"
	// MyTOTPPath is the path of the caller's authenticator app.
	MyTOTPPath = MePath + "/mfa/totp"
	// MyTOTPConfirmPath is the path that confirms an enrollment.
	MyTOTPConfirmPath = MyTOTPPath + "/confirm"
	// MyRecoveryCodesPath is the path of the caller's recovery codes.
	MyRecoveryCodesPath = MePath + "/mfa/recovery-codes"
)

// MFARateLimit limits the second steps, per client IP address, as sign-in
// links' redemptions are.
var MFARateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}

// MFAAccountRateLimit limits the operations on a user's own MFA that take a
// code, per user.
var MFAAccountRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}

// CompleteMFARequest is the body of POST /api/v1/auth/mfa. The codes have no
// schema limits, so that huma's validation errors never quote them.
type CompleteMFARequest struct {
	ChallengeToken string `json:"challenge_token" doc:"The token of the sign-in's second step, which the password sign-in or the link's redemption answered with."`
	Code           string `json:"code,omitempty" required:"false" doc:"The 6-digit code of the user's authenticator app. Give it, or recovery_code."`
	RecoveryCode   string `json:"recovery_code,omitempty" required:"false" doc:"One of the user's recovery codes, which it uses up. Give it, or code."`
}

// MFACodeRequest is the body of the operations on the caller's own MFA that
// need a code, or a recovery code to turn MFA off or make new ones.
type MFACodeRequest struct {
	Code         string `json:"code,omitempty" required:"false" doc:"A 6-digit code of the authenticator app."`
	RecoveryCode string `json:"recovery_code,omitempty" required:"false" doc:"One of the caller's recovery codes, which it uses up, in place of code: to turn MFA off, or make new codes, without the authenticator app. Not for confirming an enrollment."`
}

// MFAEnrollment is a started enrollment.
type MFAEnrollment struct {
	Secret     string    `json:"secret" doc:"The authenticator's secret, in base32, to type into an authenticator app." example:"JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"`
	OTPAuthURI string    `json:"otpauth_uri" doc:"The same secret as an otpauth:// URI, which a QR code shows to an authenticator app: issuer my-lab, the user's email address, SHA-1, 6 digits and 30 seconds."`
	ExpiresAt  time.Time `json:"expires_at" doc:"When the enrollment ends, unless a code confirms it: 10 minutes after it started."`
}

// RecoveryCodes are a user's new recovery codes.
type RecoveryCodes struct {
	RecoveryCodes []string `json:"recovery_codes" doc:"The 10 recovery codes, shown only here: each signs in once in place of a code. Keep them somewhere safe." example:"[\"abcd-efgh-ijkl-mnop\"]"`
}

type completeMFAInput struct {
	Body CompleteMFARequest
}

type mfaCodeInput struct {
	Body MFACodeRequest
}

type enrollmentOutput struct {
	Body MFAEnrollment
}

type recoveryCodesOutput struct {
	Body RecoveryCodes
}

// RegisterMFA registers on a the operations of MFA, which m serves. m is nil
// when a serves no requests, as for the OpenAPI document.
func RegisterMFA(a *api.API, m *auth.MFA) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "complete-mfa-sign-in",
			Method:      http.MethodPost,
			Path:        MFAPath,
			Summary:     "Finish a sign-in with a code",
			Description: "Finishes the sign-in of a user with MFA on, with the token of its second step and the code of " +
				"the user's authenticator app, or one of their recovery codes, which it uses up: exactly one of them. " +
				"It answers as a password sign-in does, with the session. Each code works once.\n\n" +
				"A wrong code gets a 401 invalid_mfa_code. Five wrong codes end the second step: then, and for a token " +
				"that isn't a second step's, or whose second step is used or expired, or whose user isn't active, the " +
				"answer is a 401 invalid_or_expired_challenge: sign in again. Five wrong codes of an account within 15 " +
				"minutes, in any second step, lock its second step for the next 15 minutes, even for the right code, " +
				"which is a 429 mfa_locked, and email the user. Each client IP address can make 20 attempts a minute.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusUnauthorized, http.StatusUnprocessableEntity, http.StatusTooManyRequests},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: MFARateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *completeMFAInput) (*signInOutput, error) {
		tok := secret.FromString(in.Body.ChallengeToken)
		code, recovery := secret.FromString(in.Body.Code), secret.FromString(in.Body.RecoveryCode)
		defer tok.Wipe()
		defer code.Wipe()
		defer recovery.Wipe()
		si, err := m.Complete(ctx, tok, code, recovery)
		if err != nil {
			return nil, err
		}
		defer si.Wipe()
		return &signInOutput{Body: SignInResponseOf(si)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "start-mfa-enrollment",
			Method:      http.MethodPost,
			Path:        MyTOTPPath,
			Summary:     "Start adding an authenticator app",
			Description: "Starts adding an authenticator app to the caller's account: it answers a new secret, as text " +
				"and as an otpauth:// URI for a QR code, which replaces the secret of an earlier enrollment. MFA isn't " +
				"on until POST /api/v1/me/mfa/totp/confirm confirms it with a code, within 10 minutes. A user who has " +
				"MFA on gets a 409 mfa_already_enabled.",
			Tags:   []string{"Me"},
			Errors: []int{http.StatusConflict},
		},
		Permission:          api.Authenticated,
		SessionOnly:         true,
		BeforeMFAEnrollment: true,
	}, func(ctx context.Context, _ *struct{}) (*enrollmentOutput, error) {
		e, err := m.StartEnrollment(ctx)
		if err != nil {
			return nil, err
		}
		return &enrollmentOutput{Body: MFAEnrollment{Secret: e.Secret, OTPAuthURI: e.URI, ExpiresAt: e.ExpiresAt.UTC()}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "confirm-mfa-enrollment",
			Method:      http.MethodPost,
			Path:        MyTOTPConfirmPath,
			Summary:     "Turn MFA on",
			Description: "Turns MFA on with a code of the pending enrollment's secret, and answers the 10 recovery " +
				"codes, which only this answer shows. From then on, each sign-in with a password or a link needs a " +
				"code. It signs the caller out everywhere else, as a password change does.\n\n" +
				"A wrong code gets a 401 invalid_mfa_code. Without a pending enrollment, or after it expired, the " +
				"answer is a 409 mfa_enrollment_not_started, and with MFA on already a 409 mfa_already_enabled.",
			Tags:   []string{"Me"},
			Errors: []int{http.StatusUnauthorized, http.StatusConflict},
		},
		Permission:          api.Authenticated,
		SessionOnly:         true,
		BeforeMFAEnrollment: true,
		RateLimits:          []api.RateLimit{{Limit: MFAAccountRateLimit, By: api.PerPrincipal}},
	}, func(ctx context.Context, in *mfaCodeInput) (*recoveryCodesOutput, error) {
		codes, err := m.ConfirmEnrollment(ctx, in.Body.Code)
		if err != nil {
			return nil, err
		}
		return &recoveryCodesOutput{Body: RecoveryCodes{RecoveryCodes: codes}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "disable-mfa",
			Method:      http.MethodDelete,
			Path:        MyTOTPPath,
			Summary:     "Turn MFA off",
			Description: "Turns MFA off with a code of the authenticator app, or one of the recovery codes: exactly one " +
				"of them. It deletes the authenticator's secret and the recovery codes.\n\n" +
				"A wrong code gets a 401 invalid_mfa_code, and counts towards the lockout of the second step, as at " +
				"sign-in: while it's locked, the answer is a 429 mfa_locked. A user without MFA on gets a 409 " +
				"mfa_not_enabled.",
			Tags:   []string{"Me"},
			Errors: []int{http.StatusUnauthorized, http.StatusConflict, http.StatusTooManyRequests},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
		RateLimits:  []api.RateLimit{{Limit: MFAAccountRateLimit, By: api.PerPrincipal}},
	}, func(ctx context.Context, in *mfaCodeInput) (*struct{}, error) {
		if err := m.Disable(ctx, in.Body.Code, in.Body.RecoveryCode); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "regenerate-mfa-recovery-codes",
			Method:      http.MethodPost,
			Path:        MyRecoveryCodesPath,
			Summary:     "Make new recovery codes",
			Description: "Replaces the caller's recovery codes with 10 new ones, which only this answer shows, with a " +
				"code of the authenticator app, or one of the recovery codes: exactly one of them. The old codes stop " +
				"working.\n\n" +
				"A wrong code gets a 401 invalid_mfa_code, and counts towards the lockout of the second step: while " +
				"it's locked, the answer is a 429 mfa_locked. A user without MFA on gets a 409 mfa_not_enabled.",
			Tags:   []string{"Me"},
			Errors: []int{http.StatusUnauthorized, http.StatusConflict, http.StatusTooManyRequests},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
		RateLimits:  []api.RateLimit{{Limit: MFAAccountRateLimit, By: api.PerPrincipal}},
	}, func(ctx context.Context, in *mfaCodeInput) (*recoveryCodesOutput, error) {
		codes, err := m.RegenerateRecoveryCodes(ctx, in.Body.Code, in.Body.RecoveryCode)
		if err != nil {
			return nil, err
		}
		return &recoveryCodesOutput{Body: RecoveryCodes{RecoveryCodes: codes}}, nil
	})
}
