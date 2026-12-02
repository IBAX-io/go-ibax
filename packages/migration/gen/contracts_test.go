/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package main

import (
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEscape(t *testing.T) {
	var cases = []struct {
		Source   string
		Expected template.HTML
	}{
		{`'test'`, `''test''`},
		{"`test`", "` + \"`\" + `test` + \"`\" + `"},
		{`100%`, `100%`},
	}

	for _, v := range cases {
		assert.Equal(t, v.Expected, escape(v.Source))
	}
}

func tempContract(appID, conditions, value string) (string, error) {
	file, err := os.CreateTemp("", "contract")
	if err != nil {
		return "", err
	}
	defer file.Close()

	file.Write([]byte(fmt.Sprintf(`// +prop AppID = '%s'
// +prop Conditions = '%s'
%s`, appID, conditions, value)))

	return file.Name(), nil
}

func TestLoadSource(t *testing.T) {
	value := "contract Test {}"

	path, err := tempContract("5", "true", value)
	assert.NoError(t, err)

	source, err := loadSource(path)
	assert.NoError(t, err)

	assert.Equal(t, &contract{
		Name:       filepath.Base(path),
		Source:     template.HTML(value + "\n"),
		Conditions: template.HTML("true"),
		AppID:      "5",
	}, source)
}

func TestFullNames(t *testing.T) {
	for in, want := range map[string]string{
		`ContractConditions("MainCondition")`:                    `ContractConditions("@1MainCondition")`,
		`ContractConditions("@1DeveloperCondition")`:             `ContractConditions("@1DeveloperCondition")`,
		`ContractAccess("A", "@1B") || ContractConditions ("C")`: `ContractAccess("@1A", "@1B") || ContractConditions ("@1C")`,
		`$x == "A"`: `$x == "A"`,
	} {
		if got := fullNames(in, "1"); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
	if got := fullNames(`ContractConditions("MainCondition")`, "{{.Ecosystem}}"); got != `ContractConditions("@{{.Ecosystem}}MainCondition")` {
		t.Errorf("template: got %s", got)
	}
}
