PROGRAM Sim
(* Stands in for the field: starter feedback, the tank and the flow. *)
VAR_EXTERNAL
    P101 : Motor;
    P102 : Motor;
    LIT101 : Analog;
    FIT101 : Analog;
    SimDtS : REAL;
END_VAR
VAR CONSTANT
    PumpLps : REAL := 8.0;
    DrawLps : REAL := 3.0;
    TankM3 : REAL := 5.0;
END_VAR

P101.RunFeedback := P101.Running;
P102.RunFeedback := P102.Running;
IF P101.RunFeedback THEN
    FIT101.Value := PumpLps;
ELSE
    FIT101.Value := 0.0;
END_IF;
LIT101.Value := LIMIT(0.0, LIT101.Value + (FIT101.Value - DrawLps) * SimDtS / TankM3 / 10.0, 100.0);
END_PROGRAM
