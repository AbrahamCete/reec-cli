package reec

import (
	"encoding/json"
	"testing"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

// studyFixtureBytes returns representative payloads matching the live-verified
// REec detail endpoint shapes for one EUCT identifier.
func studyFixtureBytes(t *testing.T, euct string) map[string][]byte {
	t.Helper()

	ident := make([]any, 52)
	ident[0] = 28244
	ident[1] = nil
	ident[2] = 2
	ident[3] = euct
	ident[4] = "reec.dicc.reclut.finalizado"
	ident[5] = "Título español del ensayo"
	ident[6] = "English trial title"
	ident[7] = "Objetivo principal ES"
	ident[8] = "Main objective EN"
	ident[9] = 2
	ident[10] = "Enfermedades [C] - Cáncer [C04]|"
	ident[11] = "Diseases [C] - Cancer [C04]|"
	ident[12] = 3
	ident[13] = int64(1708902000000)
	ident[14] = int64(1655935200000)
	ident[15] = int64(1654034400000)
	ident[16] = int64(1663192800000)
	ident[18] = int64(1665439200000)
	ident[19] = int64(1710000000000)
	ident[20] = int64(1720000000000)
	ident[21] = int64(1785313897000)
	ident[22] = int64(1700000000000)
	ident[23] = "Interrupción ES"
	ident[24] = "Interruption EN"
	ident[25] = int64(1705000000000)
	ident[26] = int64(1772751600000)
	ident[27] = "Fin prematuro ES"
	ident[28] = "Premature end EN"
	ident[29] = int64(1773000000000)
	ident[30] = "Fin global ES"
	ident[31] = "Global end EN"
	ident[32] = "Reinicio ES"
	ident[33] = "Restart EN"
	ident[34] = 0
	ident[35] = "GCT1015-05"
	ident[36] = int64(1666908000000)
	ident[37] = int64(1671750000000)
	ident[38] = 1
	ident[39] = int64(30607)
	ident[40] = nil
	ident[41] = 0
	ident[42] = 0
	ident[43] = 0
	ident[44] = 1
	ident[45] = 1
	ident[46] = "2017-004758-40"
	ident[47] = 0
	ident[48] = 0
	ident[49] = 0
	ident[50] = 0
	ident[51] = 0

	info := make([]any, 30)
	info[0] = 28244
	info[1] = "Título español del ensayo"
	info[2] = "English trial title"
	info[3] = "Título científico ES"
	info[4] = "Scientific title EN"
	info[5] = "Resumen ES"
	info[6] = "Summary EN"
	info[7] = "NO"
	info[8] = "Indicación pública ES"
	info[9] = "Public indication EN"
	info[10] = nil
	info[11] = nil
	info[12] = "Objetivo principal ES"
	info[13] = "Main objective EN"
	info[14] = "Variable primaria ES"
	info[15] = "Primary variable EN"
	info[16] = "Momento primario ES"
	info[17] = "Primary timepoint EN"
	info[18] = "Objetivo secundario ES"
	info[19] = "Secondary objective EN"
	info[20] = "Variable secundaria ES"
	info[21] = "Secondary variable EN"
	info[22] = "Momento secundario ES"
	info[23] = "Secondary timepoint EN"
	info[24] = 28245
	info[25] = "Criterios inclusión ES"
	info[26] = "Inclusion criteria EN"
	info[27] = "Criterios exclusión ES"
	info[28] = "Exclusion criteria EN"
	info[29] = 26937

	sponsor := []any{
		28244, "Genmab A/S", nil, "Carl Jacobsens Vej 30", "Genmab Trial Information ",
		"+4570202728", nil, "clinicaltrials@genmab.com", 26651, "Denmark",
		"Country is not provided", int64(999999000410),
	}

	drugs := [][]any{
		{
			28244, 1, "HuMax-TF-ADC", "HuMax-TF-ADC", "PRD952264", nil, nil, nil, nil,
			612, 83130, 0, "CONCENTRATE FOR SOLUTION FOR INFUSION", "Not indicated", "No Indicado", "SOLUTION FOR INFUSION",
		},
		{
			28244, 0, "Lenvatinib", "Lenvatinib", "E7080", nil, "LENVATINIB MESILATE|", nil, nil,
			598, 29621, 1, nil, "Cápsula dura", "Capsule; hard", nil,
		},
	}

	sites := [][]any{
		{
			28244, "HOSPITAL CLINICO UNIVERSITARIO VIRGEN DE LA ARRIXACA", "CARRETERA MADRID-CARTAGENA S/N",
			"Murcia", "30120", "MURCIA", "MURCIA, REGIÓN DE", "2", "ORG-100031138", "0",
			96026, "Oncology", "Jeronimo Martinez Garcia", int64(1669935600000), 1, 14, 30,
			int64(1734390000000), nil, int64(1655935200000),
		},
		{
			28244, "HOSPITAL UNIVERSITARI VALL D'HEBRON", "PASEO VALL D'HEBRON 119-129",
			"Barcelona", "08035", "BARCELONA", "CATALUÑA", "1", "ORG-100030781", "0",
			96024, "Oncology", "Ana Oaknin Benzaquen", int64(1667430000000), 1, 9, 8,
			int64(1784066400000), nil, int64(1655935200000),
		},
	}

	ceim := []any{
		28244, 107, "CEIm Hospital Universitario 12 de Octubre", "Glorieta de Málaga, S/N",
		"Madrid", "28041", "917792613", "ceic@h12o.es", "MADRID", "MADRID",
	}

	return map[string][]byte{
		"getDetailIdentifiacionByIdEstudio": mustJSON(t, ident),
		"getDetailInformacionByIdEstudio":   mustJSON(t, info),
		"getDetailOrganismoByIdEstudio":     mustJSON(t, sponsor),
		"getDetailMedicamentosIdEstudio":    mustJSON(t, drugs),
		"getDetailFasesByIdEstudio":         []byte("reec.fase.uno,reec.fase.dos"),
		"getDetailCentroByIdEstudio":        mustJSON(t, sites),
		"getDetailCeimByIdEstudio":          mustJSON(t, ceim),
	}
}
