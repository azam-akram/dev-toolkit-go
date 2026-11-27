INSERT INTO reviews (clinic_id, referral_id, status, note, version, updated_by, updated_at) VALUES
    ('riverside', 'rf-101', 'reviewed',    'Contact number confirmed and the supporting letter is on file. Ready for scheduling.', 1, 'coord-riverside', now()),
    ('riverside', 'rf-102', 'in_progress', 'Checked the date of birth (1969) so this is not the other Priya Nair.',              1, 'coord-riverside', now()),
    ('riverside', 'rf-103', 'in_progress', 'Asked the referring clinic to send the supporting letter.',                            1, 'coord-riverside', now()),
    ('riverside', 'rf-104', 'in_progress', 'No contact phone number on file. Asked reception to collect one.',                     1, 'coord-riverside', now()),
    ('hillview', 'rf-111', 'reviewed',    'Checked against Hillview Clinic records.',                                                1, 'coord-hillview', now())
ON CONFLICT (clinic_id, referral_id) DO UPDATE SET
    status     = EXCLUDED.status,
    note       = EXCLUDED.note,
    version    = EXCLUDED.version,
    updated_by = EXCLUDED.updated_by,
    updated_at = EXCLUDED.updated_at;
