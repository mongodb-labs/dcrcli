// Copyright 2023 MongoDB Inc
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package mongocredentials

import (
	"net/url"
	"testing"
)

// The collector constructs the URI from a host and port. Operators supply
// optional query parameters, which are validated separately.
func TestSetMongoURI(t *testing.T) {
	cred := Mongocredentials{Currentmongodhost: "localhost", Currentmongodport: "27017", Mongourioptions: "tls=true"}
	if err := cred.SetMongoURI(); err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse(cred.Mongouri)
	if err != nil {
		t.Fatal(err)
	}
	if uri.Scheme != "mongodb" || uri.Host != "localhost:27017" || uri.Path != "/admin" ||
		uri.Query().Get("directConnection") != "true" || uri.Query().Get("tls") != "true" {
		t.Errorf("unexpected generated URI: %s", uri)
	}
}

func TestConnectionURIOptions(t *testing.T) {
	for _, tc := range []struct {
		options string
		valid   bool
	}{
		{"tls=true&authSource=admin", true},
		{"mongodb://localhost:27017", false},
		{"tls", false},
		{"replicaSet=rs0", false},
	} {
		t.Run(tc.options, func(t *testing.T) {
			cred := Mongocredentials{Mongourioptions: tc.options}
			if err := cred.validationOfMongoConnectionURIoptions(); (err == nil) != tc.valid {
				t.Errorf("unexpected validation result for %q: %v", tc.options, err)
			}
		})
	}
}
