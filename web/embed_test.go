package web_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/web"
)

func TestDistFS(t *testing.T) {
	fsys, err := web.DistFS()
	require.NoError(t, err)
	require.NotNil(t, fsys)
}
