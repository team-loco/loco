package audit

import (
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	_ "github.com/team-loco/loco/gen/go/loco/audit/v1"
	_ "github.com/team-loco/loco/gen/go/loco/config/v1"
	_ "github.com/team-loco/loco/gen/go/loco/event/v1"
	_ "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

// readVerbs start the names of RPCs that change nothing.
var readVerbs = []string{"Get", "List", "Stream", "Watch", "Query", "Tail", "Check", "WhoAmI", "Resolve", "Plan"}

// readsOnly reports whether the procedure's name starts with a read verb.
func readsOnly(procedure string) bool {
	name := procedure[strings.LastIndex(procedure, "/")+1:]
	return slices.ContainsFunc(readVerbs, func(verb string) bool { return strings.HasPrefix(name, verb) })
}

func TestEveryStateChangingRPCDeclaresAnAuditAction(t *testing.T) {
	procedures := map[string]bool{}
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(string(file.Package()), "loco.") {
			return true
		}
		services := file.Services()
		for i := range services.Len() {
			methods := services.Get(i).Methods()
			for j := range methods.Len() {
				method := methods.Get(j)
				procedures["/"+string(services.Get(i).FullName())+"/"+string(method.Name())] = true
			}
		}
		return true
	})
	if len(procedures) == 0 {
		t.Fatal("found no Loco RPCs")
	}
	for procedure := range procedures {
		_, audited := declared[procedure]
		_, exempt := notAudited[procedure]
		if audited && exempt {
			t.Errorf("%s both declares audit actions and is listed as not audited", procedure)
		}
		if audited && len(declared[procedure]) == 0 {
			t.Errorf("%s declares an empty list of audit actions", procedure)
		}
		if audited || exempt {
			continue
		}
		if readsOnly(procedure) {
			continue
		}
		t.Errorf("%s changes state but declares no audit action; add it to declared or notAudited", procedure)
	}
	for procedure := range declared {
		if !procedures[procedure] {
			t.Errorf("declared lists %s, which no service has", procedure)
		}
	}
	for procedure := range notAudited {
		if !procedures[procedure] {
			t.Errorf("notAudited lists %s, which no service has", procedure)
		}
	}
}
