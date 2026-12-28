/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

const (
	testNamespace     = "default"
	testSecretName    = "test-secret"
	testDomainKey     = "prodDomain"
	testSubdomain     = "app"
	testFQDN          = "app.example.com"
	testLetsEncrypt   = "letsencrypt"
	testIssuerName    = "test-issuer"
	testServiceName   = "app-service"
	testServicePort   = "http"
	testSvcName       = "test-svc"
	testTLSSecretName = "my-tls-secret"
	testIssuerKind    = "Issuer"
	testDomain        = "example.com"
	testWebSubdomain  = "web"
	testWebFQDN       = "web.example.com"
	testWebMatch      = "Host(`web.example.com`)"
	testWebCertName   = "web-cert-certificate"
	testOtherFQDN     = "other.example.com"
	testOtherMatch    = "Host(`other.example.com`)"
	testManagedBy     = "homelab-alm"
	testCustomIssuer  = "custom-issuer"
)
