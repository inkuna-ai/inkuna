package engine

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
)

func TestThePublicDefinitionTypesKeepTheViewsKeys(t *testing.T) {
	t.Parallel()
	public, internal := jsonKeys(reflect.TypeOf(DefinitionUser{})), jsonKeys(reflect.TypeOf(app.DefinitionUser{}))
	if !slices.Equal(public, internal) {
		t.Errorf("DefinitionUser writes %v, the view's wrote %v", public, internal)
	}
}

// Nobody uses a global definition that does not exist.
func TestGlobalDefinitionUsersReadThroughLocal(t *testing.T) {
	t.Parallel()
	_, local := offlineEngine(t)
	users, err := local.GlobalDefinitionUsers(context.Background(), "stages.yaml", "no-such-stage")
	if err != nil || len(users) != 0 {
		t.Fatalf("the users of a definition nobody has = %+v %v, want none", users, err)
	}
}
