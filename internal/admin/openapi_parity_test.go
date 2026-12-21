package admin_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/api"
	portalapi "github.com/utkuozdemir/kapi/api/portal"
)

// TestOpenAPISharedUsageSchemaParity verifies that schemas converted through remarshal
// remain structurally identical between api/openapi.yaml and api/portal/openapi.yaml.
func TestOpenAPISharedUsageSchemaParity(t *testing.T) {
	loader := openapi3.NewLoader()
	adminDoc, err := loader.LoadFromData(api.Spec)
	require.NoError(t, err)
	portalDoc, err := loader.LoadFromData(portalapi.Spec)
	require.NoError(t, err)

	sharedRoots := []string{"UsageReport", "SharedUsageReport"}
	visited := make(map[string]bool)
	var queue []string
	queue = append(queue, sharedRoots...)

	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if visited[name] {
			continue
		}
		visited[name] = true

		adminRef := adminDoc.Components.Schemas[name]
		portalRef := portalDoc.Components.Schemas[name]
		require.NotNil(t, adminRef, "admin schema %q missing", name)
		require.NotNil(t, portalRef, "portal schema %q missing", name)
		require.NotNil(t, adminRef.Value, "admin schema %q value nil", name)
		require.NotNil(t, portalRef.Value, "portal schema %q value nil", name)

		assertSchemaStructurallyEqual(t, name, adminRef.Value, portalRef.Value, &queue)
	}
}

func assertSchemaStructurallyEqual(
	t *testing.T,
	path string,
	a, b *openapi3.Schema,
	queue *[]string,
) {
	t.Helper()

	require.Equal(t, a.Type, b.Type, "%s: type mismatch", path)
	require.Equal(t, a.Format, b.Format, "%s: format mismatch", path)
	require.Equal(t, a.Nullable, b.Nullable, "%s: nullable mismatch", path)
	require.Equal(t, a.Enum, b.Enum, "%s: enum mismatch", path)

	aReq := slices.Clone(a.Required)
	bReq := slices.Clone(b.Required)
	slices.Sort(aReq)
	slices.Sort(bReq)
	require.Equal(t, aReq, bReq, "%s: required mismatch", path)

	aKeys := slices.Sorted(maps.Keys(a.Properties))
	bKeys := slices.Sorted(maps.Keys(b.Properties))
	require.Equal(t, aKeys, bKeys, "%s: properties mismatch", path)

	for _, k := range aKeys {
		pa := a.Properties[k]
		pb := b.Properties[k]
		require.Equal(t, pa.Ref, pb.Ref, "%s.%s: ref mismatch", path, k)
		if pa.Ref != "" {
			*queue = append(*queue, schemaNameFromRef(pa.Ref))
			continue
		}
		assertSchemaStructurallyEqual(t, path+"."+k, pa.Value, pb.Value, queue)
	}

	require.Equal(t, a.Items == nil, b.Items == nil, "%s: items presence mismatch", path)
	if a.Items != nil && b.Items != nil {
		require.Equal(t, a.Items.Ref, b.Items.Ref, "%s[]: ref mismatch", path)
		if a.Items.Ref != "" {
			*queue = append(*queue, schemaNameFromRef(a.Items.Ref))
		} else {
			assertSchemaStructurallyEqual(t, path+"[]", a.Items.Value, b.Items.Value, queue)
		}
	}
}

func schemaNameFromRef(ref string) string {
	const prefix = "#/components/schemas/"
	if len(ref) > len(prefix) && ref[:len(prefix)] == prefix {
		return ref[len(prefix):]
	}

	return ref
}
