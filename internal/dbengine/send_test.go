package dbengine

import (
	"os/exec"
	"strings"
	"testing"
)

// The mode that MySQL 8 does not know any more goes from the lines that set it, and from nothing else.
func TestMySQLModes(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	const in = `/*!50003 SET sql_mode              = 'STRICT_TRANS_TABLES,NO_AUTO_CREATE_USER,NO_ENGINE_SUBSTITUTION' */ ;
/*!50003 SET sql_mode              = 'STRICT_TRANS_TABLES,NO_AUTO_CREATE_USER' */ ;;
/*!50003 SET sql_mode              = 'NO_AUTO_CREATE_USER,ANSI' */ ;
/*!50003 SET sql_mode              = @saved_sql_mode */ ;
INSERT INTO ` + "`t`" + ` VALUES ('/*!50003 SET sql_mode = ,NO_AUTO_CREATE_USER');
`
	want := strings.NewReplacer("TABLES,NO_AUTO_CREATE_USER", "TABLES", "'NO_AUTO_CREATE_USER,", "'").Replace(in)
	cmd := exec.Command("bash", "-c", mysqlModes)
	cmd.Stdin = strings.NewReader(in)
	if out, err := cmd.Output(); err != nil || string(out) != want {
		t.Errorf("%v\n%s", err, out)
	}
}
