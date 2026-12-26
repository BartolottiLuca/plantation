{{/*
Refuses what the app would refuse to start with (SPEC.md §12). The strategy is
Recreate, so by the time a pod says so the old one is already gone; a chart that
does not render leaves it running.
*/}}
{{- define "plantation.checkSignIn" -}}
{{- $s := .Values.signIn -}}
{{- $flags := list "true" "false" "1" "0" "yes" "no" -}}
{{- range $name := list "enabled" "signUpOpen" -}}
{{- if not (has (toString (get $s $name) | lower) $flags) -}}
{{- fail (printf "signIn.%s must be true or false." $name) -}}
{{- end -}}
{{- end -}}
{{- if or (lt (int $s.smtp.port) 1) (gt (int $s.smtp.port) 65535) -}}
{{- fail "signIn.smtp.port must be a port number." -}}
{{- end -}}
{{- $email := "^[^@\\s<>]+@[^@\\s<>]+\\.[^@\\s<>]+$" -}}
{{- if and $s.operatorEmail (not (regexMatch $email $s.operatorEmail)) -}}
{{- fail "signIn.operatorEmail must be one bare email address." -}}
{{- end -}}
{{- if and $s.smtp.from (not (regexMatch $email $s.smtp.from)) -}}
{{- fail "signIn.smtp.from must be one bare email address." -}}
{{- end -}}
{{- if and $s.smtp.host (regexMatch "[/@\\s]|[^:]:[0-9]+$" $s.smtp.host) -}}
{{- fail "signIn.smtp.host must be a host name alone; the port goes in signIn.smtp.port." -}}
{{- end -}}
{{- if include "plantation.signIn" . -}}
{{- if not $s.operatorEmail -}}
{{- fail "signIn.enabled needs signIn.operatorEmail: without it nobody could sign in." -}}
{{- end -}}
{{- if ne (empty $s.google.clientID) (empty $s.google.existingSecretName) -}}
{{- fail "signIn.google.clientID and signIn.google.existingSecretName go together: set both or neither." -}}
{{- end -}}
{{- if ne (empty $s.smtp.username) (empty $s.smtp.existingSecretName) -}}
{{- fail "signIn.smtp.username and signIn.smtp.existingSecretName go together: set both or neither." -}}
{{- end -}}
{{- if ne (empty $s.smtp.host) (empty $s.smtp.from) -}}
{{- fail "signIn.smtp.host and signIn.smtp.from go together: set both or neither." -}}
{{- end -}}
{{- if and $s.smtp.username (not $s.smtp.host) -}}
{{- fail "signIn.smtp.username is set but signIn.smtp.host is not." -}}
{{- end -}}
{{- if not (or $s.smtp.host $s.google.clientID) -}}
{{- fail "signIn.enabled needs a way to sign in: set signIn.smtp.host or signIn.google.clientID." -}}
{{- end -}}
{{- if .Values.writeToken.existingSecretName -}}
{{- fail "signIn.enabled and writeToken.existingSecretName are both set: a browser cannot send the token." -}}
{{- end -}}
{{- if not (regexMatch "^(https://|http://(localhost|127\\.0\\.0\\.1|\\[::1\\])(:|/|$))" .Values.config.baseURL) -}}
{{- fail "signIn.enabled needs config.baseURL to be https." -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
"true" while sign-in is on, else empty. As a string, because in a template the
value "false" is true.
*/}}
{{- define "plantation.signIn" -}}
{{- if has (toString .Values.signIn.enabled | lower) (list "true" "1" "yes") -}}true{{- end -}}
{{- end -}}
