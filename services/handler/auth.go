package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	cognitotypes "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"
)

type registerRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type confirmRequest struct {
	Email string `json:"email"`
	Code  string `json:"code"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type loginResponse struct {
	AccessToken  string `json:"access_token"`
	IDToken      string `json:"id_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int32  `json:"expires_in"`
}

func Register(cognito *cognitoidentityprovider.Client, clientID string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req registerRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.Email == "" || req.Password == "" {
			http.Error(w, "email and password are required", http.StatusBadRequest)
			return
		}

		out, err := cognito.SignUp(r.Context(), &cognitoidentityprovider.SignUpInput{
			ClientId: aws.String(clientID),
			Username: aws.String(req.Email),
			Password: aws.String(req.Password),
			UserAttributes: []cognitotypes.AttributeType{
				{Name: aws.String("email"), Value: aws.String(req.Email)},
			},
		})
		if err != nil {
			var exists *cognitotypes.UsernameExistsException
			if errors.As(err, &exists) {
				http.Error(w, "email already registered", http.StatusConflict)
				return
			}
			var invalid *cognitotypes.InvalidPasswordException
			if errors.As(err, &invalid) {
				http.Error(w, fmt.Sprintf("invalid password: %v", invalid.ErrorMessage()), http.StatusBadRequest)
				return
			}
			slog.Error("cognito SignUp failed", "error", err)
			http.Error(w, "registration failed", http.StatusInternalServerError)
			return
		}

		if _, err := db.ExecContext(r.Context(),
			`INSERT INTO users (cognito_sub, email) VALUES ($1, $2)`,
			aws.ToString(out.UserSub), req.Email,
		); err != nil {
			http.Error(w, "failed to record user", http.StatusInternalServerError)
			return
		}

		slog.Info("user registered", "email", req.Email)
		w.WriteHeader(http.StatusCreated)
	}
}

func Confirm(cognito *cognitoidentityprovider.Client, clientID string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req confirmRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.Email == "" || req.Code == "" {
			http.Error(w, "email and code are required", http.StatusBadRequest)
			return
		}

		if _, err := cognito.ConfirmSignUp(r.Context(), &cognitoidentityprovider.ConfirmSignUpInput{
			ClientId:         aws.String(clientID),
			Username:         aws.String(req.Email),
			ConfirmationCode: aws.String(req.Code),
		}); err != nil {
			var mismatch *cognitotypes.CodeMismatchException
			if errors.As(err, &mismatch) {
				http.Error(w, "invalid confirmation code", http.StatusBadRequest)
				return
			}
			var expired *cognitotypes.ExpiredCodeException
			if errors.As(err, &expired) {
				http.Error(w, "confirmation code expired", http.StatusBadRequest)
				return
			}
			slog.Error("cognito ConfirmSignUp failed", "email", req.Email, "error", err)
			http.Error(w, "confirmation failed", http.StatusInternalServerError)
			return
		}

		if _, err := db.ExecContext(r.Context(),
			`UPDATE users SET confirmed_at = NOW() WHERE email = $1`,
			req.Email,
		); err != nil {
			http.Error(w, "failed to confirm user", http.StatusInternalServerError)
			return
		}

		slog.Info("user confirmed", "email", req.Email)
		w.WriteHeader(http.StatusNoContent)
	}
}

func DeleteUser(cognito *cognitoidentityprovider.Client, userPoolID string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")

		callerID, _ := UserIDFromContext(r.Context())
		if callerID != id {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}

		var cognitoSub, email string
		if err := db.QueryRowContext(r.Context(),
			`SELECT cognito_sub, email FROM users WHERE id = $1`, id,
		).Scan(&cognitoSub, &email); err != nil {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}

		if _, err := cognito.AdminDeleteUser(r.Context(), &cognitoidentityprovider.AdminDeleteUserInput{
			UserPoolId: aws.String(userPoolID),
			Username:   aws.String(email),
		}); err != nil {
			slog.Error("cognito AdminDeleteUser failed", "email", email, "error", err)
			http.Error(w, "failed to delete user", http.StatusInternalServerError)
			return
		}

		db.ExecContext(r.Context(), `DELETE FROM users WHERE id = $1`, id)

		slog.Info("user deleted", "email", email)
		w.WriteHeader(http.StatusNoContent)
	}
}

func Login(cognito *cognitoidentityprovider.Client, clientID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req loginRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.Email == "" || req.Password == "" {
			http.Error(w, "email and password are required", http.StatusBadRequest)
			return
		}

		out, err := cognito.InitiateAuth(r.Context(), &cognitoidentityprovider.InitiateAuthInput{
			AuthFlow: cognitotypes.AuthFlowTypeUserPasswordAuth,
			ClientId: aws.String(clientID),
			AuthParameters: map[string]string{
				"USERNAME": req.Email,
				"PASSWORD": req.Password,
			},
		})
		if err != nil {
			var notAuth *cognitotypes.NotAuthorizedException
			if errors.As(err, &notAuth) {
				http.Error(w, "incorrect email or password", http.StatusUnauthorized)
				return
			}
			var notConfirmed *cognitotypes.UserNotConfirmedException
			if errors.As(err, &notConfirmed) {
				http.Error(w, "email not confirmed", http.StatusForbidden)
				return
			}
			slog.Error("cognito InitiateAuth failed", "email", req.Email, "error", err)
			http.Error(w, "login failed", http.StatusInternalServerError)
			return
		}

		res := out.AuthenticationResult
		slog.Info("user logged in", "email", req.Email)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(loginResponse{
			AccessToken:  aws.ToString(res.AccessToken),
			IDToken:      aws.ToString(res.IdToken),
			RefreshToken: aws.ToString(res.RefreshToken),
			ExpiresIn:    res.ExpiresIn,
		})
	}
}
